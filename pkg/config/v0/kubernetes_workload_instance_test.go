package v0

import (
	"encoding/json"
	"fmt"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"strconv"
	"strings"
	"testing"
	"time"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"

	"gorm.io/datatypes"

	apiserver_lib "github.com/threeport/threeport/pkg/api-server/lib/v0"
	api_v0 "github.com/threeport/threeport/pkg/api/v0"
	util "github.com/threeport/threeport/pkg/util/v0"
)

// respondWithObject writes obj as a single-item apiserver_lib.Response with a
// 200 status.
func respondWithObject(t *testing.T, w http.ResponseWriter, obj apiserver_lib.Object) {
	t.Helper()
	respondWithObjectStatus(t, w, obj, http.StatusOK)
}

// respondWithObjectStatus writes obj as a single-item apiserver_lib.Response
// with the given status code - needed for Create, which the client only
// accepts as a 201.
func respondWithObjectStatus(t *testing.T, w http.ResponseWriter, obj apiserver_lib.Object, statusCode int) {
	t.Helper()
	body, err := json.Marshal(apiserver_lib.Response{
		Status: apiserver_lib.Status{Code: statusCode, Message: http.StatusText(statusCode)},
		Data:   []apiserver_lib.Object{obj},
	})
	require.NoError(t, err)
	w.Header().Set("Content-Type", "application/json")
	w.WriteHeader(statusCode)
	_, _ = w.Write(body)
}

// resourceDefinitions is what the controller renders an overlay against: the
// definition's stored resource definitions, not its YAMLDocument.
func resourceDefinitions(definitionID uint) []apiserver_lib.Object {
	jsonDefinition := datatypes.JSON(`{"apiVersion":"apps/v1","kind":"Deployment","metadata":{"name":"myapp"},"spec":{"replicas":1}}`)

	return []apiserver_lib.Object{
		api_v0.KubernetesWorkloadResourceDefinition{
			JSONDefinition:                 &jsonDefinition,
			KubernetesWorkloadDefinitionID: &definitionID,
		},
	}
}

// respondWithObjects writes several objects as one 200 response.
func respondWithObjects(t *testing.T, w http.ResponseWriter, objects []apiserver_lib.Object) {
	t.Helper()
	body, err := json.Marshal(apiserver_lib.Response{
		Status: apiserver_lib.Status{Code: http.StatusOK, Message: http.StatusText(http.StatusOK)},
		Data:   objects,
	})
	require.NoError(t, err)
	w.Header().Set("Content-Type", "application/json")
	_, _ = w.Write(body)
}

// TestGetKubernetesRuntimeInstanceAndCheckId is a regression test for a bug
// where the "moved" result was inverted: the function returned true (the
// value every caller treats as "reject this replace, the object was moved")
// for the two cases that are NOT a move - no runtime name given (falls back
// to the existing ID) and a given name that resolves back to the existing
// ID - and false, with a nil *api_v0.KubernetesRuntimeInstance, for the one
// case that IS a move. Every one of the 5 Replace() call sites in this
// package (kubernetes_workload_instance.go, gateway_instance.go,
// helm_workload_instance.go, observability_stack_instance.go,
// secret_instance.go) does `if moved { return error }` and then dereferences
// the returned instance's Name to build that error message, so the old
// behavior meant: every ordinary replace call was rejected as "may not be
// moved", and an actual move would nil-pointer-panic instead of returning a
// clean error.
func TestGetKubernetesRuntimeInstanceAndCheckId(t *testing.T) {
	existingRuntimeID := uint(10)
	otherRuntimeID := uint(20)
	existingRuntimeName := "existing-runtime"
	otherRuntimeName := "other-runtime"

	t.Run("no name provided falls back to the existing ID and is not a move", func(t *testing.T) {
		srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
			require.Equal(t, http.MethodGet, r.Method)
			require.Equal(t, fmt.Sprintf("%s/%d", api_v0.PathKubernetesRuntimeInstances, existingRuntimeID), r.URL.Path)
			respondWithObject(t, w, api_v0.KubernetesRuntimeInstance{
				Common:   api_v0.Common{ID: &existingRuntimeID},
				Instance: api_v0.Instance{Name: &existingRuntimeName},
			})
		}))
		defer srv.Close()

		kri, moved, err := getKubernetesRuntimeInstanceAndCheckId(
			&http.Client{}, strings.TrimPrefix(srv.URL, "http://"), nil, &existingRuntimeID,
		)
		require.NoError(t, err)
		assert.False(t, moved, "no name provided should never be reported as a move")
		require.NotNil(t, kri)
		assert.Equal(t, existingRuntimeID, *kri.ID)
	})

	t.Run("name provided that matches the existing ID is not a move", func(t *testing.T) {
		srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
			require.Equal(t, http.MethodGet, r.Method)
			require.Equal(t, existingRuntimeName, r.URL.Query().Get("name"))
			respondWithObject(t, w, api_v0.KubernetesRuntimeInstance{
				Common:   api_v0.Common{ID: &existingRuntimeID},
				Instance: api_v0.Instance{Name: &existingRuntimeName},
			})
		}))
		defer srv.Close()

		kri, moved, err := getKubernetesRuntimeInstanceAndCheckId(
			&http.Client{}, strings.TrimPrefix(srv.URL, "http://"),
			&KubernetesRuntimeInstanceValues{Name: &existingRuntimeName}, &existingRuntimeID,
		)
		require.NoError(t, err)
		assert.False(t, moved, "a name that resolves back to the existing ID should not be reported as a move")
		require.NotNil(t, kri)
		assert.Equal(t, existingRuntimeID, *kri.ID)
	})

	t.Run("name provided that resolves to a different ID is a move", func(t *testing.T) {
		srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
			require.Equal(t, http.MethodGet, r.Method)
			require.Equal(t, otherRuntimeName, r.URL.Query().Get("name"))
			respondWithObject(t, w, api_v0.KubernetesRuntimeInstance{
				Common:   api_v0.Common{ID: &otherRuntimeID},
				Instance: api_v0.Instance{Name: &otherRuntimeName},
			})
		}))
		defer srv.Close()

		kri, moved, err := getKubernetesRuntimeInstanceAndCheckId(
			&http.Client{}, strings.TrimPrefix(srv.URL, "http://"),
			&KubernetesRuntimeInstanceValues{Name: &otherRuntimeName}, &existingRuntimeID,
		)
		require.NoError(t, err)
		assert.True(t, moved, "a name that resolves to a different ID must be reported as a move")
		// callers dereference kri.Name to build the "may not be moved" error
		// message - a nil kri here is exactly what caused the panic.
		require.NotNil(t, kri, "kri must not be nil when moved is true, or callers building the error message will panic")
		assert.Equal(t, otherRuntimeName, *kri.Name)
	})
}

// TestKubernetesWorkloadInstanceConfig_Replace_PreservesInstanceState is a
// regression test covering two related bugs in Replace(), both stemming
// from the same root cause: Replace sends a PUT (full replace), so any
// field left unset on the outgoing object is written as nil, clearing
// whatever the server previously had.
//
//   - KustomizeOverlay: an omitted value was sent as an explicit clear and
//     rejected by the API, since KustomizeOverlay is immutable once set
//     (kubernetes_workload_validate.go) - so replacing an overlaid instance
//     to change an unrelated field (e.g. renaming it) was impossible.
//   - Status and Reconciled: these are controller-owned state, not
//     something Replace's caller is trying to set. An omitted value
//     silently cleared an instance's reconciliation progress on every
//     replace, and since Replace dereferences the response's Status
//     immediately afterward, an omitted Status also made every replace
//     panic once the server actually cleared it.
//
// This also exercises the getKubernetesRuntimeInstanceAndCheckId fix above
// end to end: Replace() would have failed with "may not be moved" before
// ever reaching the PUT if that bug were still present.
func TestKubernetesWorkloadInstanceConfig_Replace_PreservesInstanceState(t *testing.T) {
	yamlDoc := "apiVersion: apps/v1\nkind: Deployment\nmetadata:\n  name: myapp\nspec:\n  replicas: 1\n"
	existingID := uint(1)
	runtimeInstanceID := uint(2)
	definitionID := uint(3)
	name := "test-instance"
	newName := "renamed-instance"
	definitionName := "test-definition"
	overlay := "patches:\n  - target:\n      kind: Deployment\n      name: myapp\n    patch: |-\n      apiVersion: apps/v1\n      kind: Deployment\n      metadata:\n        name: myapp\n      spec:\n        replicas: 3\n"

	createdAt := time.Now()
	existing := api_v0.KubernetesWorkloadInstance{
		Common:                         api_v0.Common{ID: &existingID, CreatedAt: &createdAt},
		Instance:                       api_v0.Instance{Name: &name},
		Reconciliation:                 api_v0.Reconciliation{Reconciled: util.Ptr(true)},
		KubernetesRuntimeInstanceID:    &runtimeInstanceID,
		KubernetesWorkloadDefinitionID: &definitionID,
		KustomizeOverlay:               &overlay,
		Status:                         util.Ptr("Up"),
	}

	handlerErrCh := make(chan error, 1)

	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		switch {
		case r.Method == http.MethodGet && r.URL.Path == api_v0.PathKubernetesWorkloadInstances:
			// Replace() looks up the existing instance by name first.
			require.Equal(t, name, r.URL.Query().Get("name"))
			respondWithObject(t, w, existing)

		case r.Method == http.MethodGet && r.URL.Path == fmt.Sprintf("%s/%s", api_v0.PathKubernetesRuntimeInstances, strconv.Itoa(int(runtimeInstanceID))):
			// no KubernetesRuntimeInstance name given in the config, so
			// getKubernetesRuntimeInstanceAndCheckId falls back to fetching
			// by the existing FK.
			respondWithObject(t, w, api_v0.KubernetesRuntimeInstance{
				Common:   api_v0.Common{ID: &runtimeInstanceID},
				Instance: api_v0.Instance{Name: util.Ptr("some-runtime")},
			})

		case r.Method == http.MethodGet && strings.HasPrefix(r.URL.Path, api_v0.PathKubernetesWorkloadResourceDefinitions):
			respondWithObjects(t, w, resourceDefinitions(definitionID))

		case r.Method == http.MethodGet && r.URL.Path == api_v0.PathKubernetesWorkloadDefinitions:
			require.Equal(t, definitionName, r.URL.Query().Get("name"))
			respondWithObject(t, w, api_v0.KubernetesWorkloadDefinition{
				Common:       api_v0.Common{ID: &definitionID},
				YAMLDocument: &yamlDoc,
			})

		case r.Method == http.MethodPut:
			var payload api_v0.KubernetesWorkloadInstance
			if err := json.NewDecoder(r.Body).Decode(&payload); err != nil {
				handlerErrCh <- fmt.Errorf("failed to decode PUT request body: %w", err)
				http.Error(w, err.Error(), http.StatusBadRequest)
				return
			}

			assert.Equal(t, &overlay, payload.KustomizeOverlay, "KustomizeOverlay must be preserved in the replace payload")
			assert.Equal(t, &newName, payload.Name, "Name must reflect the requested rename")
			// Status and Reconciled are controller-owned state, not
			// something Replace's caller is trying to set - PUT is a full
			// replace, so omitting them here would clear them server-side,
			// and Status is dereferenced by Replace after this call
			// returns, so an omitted (nil) Status also used to panic.
			assert.Equal(t, existing.Status, payload.Status, "Status must be preserved in the replace payload, not cleared")
			assert.Equal(t, existing.Reconciled, payload.Reconciled, "Reconciled must be preserved in the replace payload, not cleared")

			// echo back exactly what was received, plus only the fields the
			// client legitimately strips from the outgoing payload itself
			// (ID/CreatedAt/UpdatedAt) - a real API response would still
			// include these. Deliberately NOT force-setting Status/Reconciled
			// here: doing so would let Replace's own bug (never setting them
			// on the request) go uncaught, since the response would show the
			// right value regardless of what was actually sent.
			payload.ID = &existingID
			payload.CreatedAt = &createdAt
			respondWithObject(t, w, payload)

		default:
			err := fmt.Errorf("unexpected request: %s %s", r.Method, r.URL.String())
			handlerErrCh <- err
			http.Error(w, err.Error(), http.StatusMethodNotAllowed)
		}
	}))
	defer srv.Close()

	config := &KubernetesWorkloadInstanceConfig{
		KubernetesWorkloadInstance: KubernetesWorkloadInstanceValues{
			Name: &newName,
			KubernetesWorkloadDefinition: &KubernetesWorkloadDefinitionValues{
				Name: &definitionName,
			},
		},
	}

	_, err := config.Replace(&http.Client{}, strings.TrimPrefix(srv.URL, "http://"), name)

	select {
	case handlerErr := <-handlerErrCh:
		t.Fatalf("mock server handler error: %v", handlerErr)
	default:
	}

	require.NoError(t, err, "Replace should succeed and preserve the existing KustomizeOverlay")
}

// TestKubernetesWorkloadInstanceConfig_Create_SetsKustomizeOverlay is a
// regression test for a review finding on PR #564: KustomizeOverlay was
// reachable only via a direct client_v0.CreateKubernetesWorkloadInstance
// call, not from KubernetesWorkloadInstanceValues - a config file following
// the documented tptctl apply -f pattern (e.g.
// samples/kubernetes-workload/wordpress-kubernetes-workload-instance-local.yaml)
// had no way to set it; the field was silently dropped with no error.
func TestKubernetesWorkloadInstanceConfig_Create_SetsKustomizeOverlay(t *testing.T) {
	definitionID := uint(1)
	runtimeInstanceID := uint(2)
	createdID := uint(3)
	name := "test-instance"
	definitionName := "test-definition"
	runtimeName := "default-runtime"
	overlay := "patches:\n  - target:\n      kind: Deployment\n      name: myapp\n    patch: |-\n      apiVersion: apps/v1\n      kind: Deployment\n      metadata:\n        name: myapp\n      spec:\n        replicas: 3\n"
	yamlDoc := "apiVersion: apps/v1\nkind: Deployment\nmetadata:\n  name: myapp\n"

	createdAt := time.Now()
	handlerErrCh := make(chan error, 1)

	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		switch {
		case r.Method == http.MethodGet && r.URL.Path == api_v0.PathKubernetesRuntimeInstances && r.URL.Query().Get("defaultruntime") == "true":
			// no KubernetesRuntimeInstance given in the config, so Create
			// falls back to the control plane's default runtime.
			respondWithObject(t, w, api_v0.KubernetesRuntimeInstance{
				Common:   api_v0.Common{ID: &runtimeInstanceID},
				Instance: api_v0.Instance{Name: &runtimeName},
			})

		case r.Method == http.MethodGet && strings.HasPrefix(r.URL.Path, api_v0.PathKubernetesWorkloadResourceDefinitions):
			respondWithObjects(t, w, resourceDefinitions(definitionID))

		case r.Method == http.MethodGet && r.URL.Path == api_v0.PathKubernetesWorkloadDefinitions:
			require.Equal(t, definitionName, r.URL.Query().Get("name"))
			respondWithObject(t, w, api_v0.KubernetesWorkloadDefinition{
				Common:       api_v0.Common{ID: &definitionID},
				YAMLDocument: &yamlDoc,
			})

		case r.Method == http.MethodPost && r.URL.Path == api_v0.PathKubernetesWorkloadInstances:
			var payload api_v0.KubernetesWorkloadInstance
			if err := json.NewDecoder(r.Body).Decode(&payload); err != nil {
				handlerErrCh <- fmt.Errorf("failed to decode POST request body: %w", err)
				http.Error(w, err.Error(), http.StatusBadRequest)
				return
			}

			assert.Equal(t, &overlay, payload.KustomizeOverlay, "KustomizeOverlay must be set on the create payload")

			payload.ID = &createdID
			payload.CreatedAt = &createdAt
			payload.Status = util.Ptr("Pending")
			respondWithObjectStatus(t, w, payload, http.StatusCreated)

		default:
			err := fmt.Errorf("unexpected request: %s %s", r.Method, r.URL.String())
			handlerErrCh <- err
			http.Error(w, err.Error(), http.StatusMethodNotAllowed)
		}
	}))
	defer srv.Close()

	config := &KubernetesWorkloadInstanceConfig{
		KubernetesWorkloadInstance: KubernetesWorkloadInstanceValues{
			Name: &name,
			KubernetesWorkloadDefinition: &KubernetesWorkloadDefinitionValues{
				Name: &definitionName,
			},
			KustomizeOverlay: &overlay,
		},
	}

	created, err := config.Create(&http.Client{}, strings.TrimPrefix(srv.URL, "http://"))

	select {
	case handlerErr := <-handlerErrCh:
		t.Fatalf("mock server handler error: %v", handlerErr)
	default:
	}

	require.NoError(t, err)
	require.NotNil(t, created)
	assert.Equal(t, &overlay, created.KubernetesWorkloadInstance.KustomizeOverlay, "KustomizeOverlay must be returned in the created config")
}

// TestKubernetesWorkloadInstanceConfig_Replace_PassesThroughExplicitOverlayChange
// covers the other half of the Replace() KustomizeOverlay logic: when a
// config does explicitly set a different value (as opposed to leaving the
// field unset, covered by TestKubernetesWorkloadInstanceConfig_Replace_PreservesInstanceState),
// that new value is sent through as-is rather than silently overridden back
// to the existing one - the API's own immutability check is what rejects it,
// not client-side logic duplicating that rule.
func TestKubernetesWorkloadInstanceConfig_Replace_PassesThroughExplicitOverlayChange(t *testing.T) {
	yamlDoc := "apiVersion: apps/v1\nkind: Deployment\nmetadata:\n  name: myapp\nspec:\n  replicas: 1\n"
	existingID := uint(1)
	runtimeInstanceID := uint(2)
	definitionID := uint(3)
	name := "test-instance"
	definitionName := "test-definition"
	existingOverlay := "patches:\n  - target:\n      kind: Deployment\n      name: myapp\n    patch: |-\n      apiVersion: apps/v1\n      kind: Deployment\n      metadata:\n        name: myapp\n      spec:\n        replicas: 3\n"
	newOverlay := "patches:\n  - target:\n      kind: Deployment\n      name: myapp\n    patch: |-\n      apiVersion: apps/v1\n      kind: Deployment\n      metadata:\n        name: myapp\n      spec:\n        replicas: 5\n"

	createdAt := time.Now()
	existing := api_v0.KubernetesWorkloadInstance{
		Common:                         api_v0.Common{ID: &existingID, CreatedAt: &createdAt},
		Instance:                       api_v0.Instance{Name: &name},
		Reconciliation:                 api_v0.Reconciliation{Reconciled: util.Ptr(true)},
		KubernetesRuntimeInstanceID:    &runtimeInstanceID,
		KubernetesWorkloadDefinitionID: &definitionID,
		KustomizeOverlay:               &existingOverlay,
		Status:                         util.Ptr("Up"),
	}

	handlerErrCh := make(chan error, 1)

	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		switch {
		case r.Method == http.MethodGet && r.URL.Path == api_v0.PathKubernetesWorkloadInstances:
			require.Equal(t, name, r.URL.Query().Get("name"))
			respondWithObject(t, w, existing)

		case r.Method == http.MethodGet && r.URL.Path == fmt.Sprintf("%s/%s", api_v0.PathKubernetesRuntimeInstances, strconv.Itoa(int(runtimeInstanceID))):
			respondWithObject(t, w, api_v0.KubernetesRuntimeInstance{
				Common:   api_v0.Common{ID: &runtimeInstanceID},
				Instance: api_v0.Instance{Name: util.Ptr("some-runtime")},
			})

		case r.Method == http.MethodGet && strings.HasPrefix(r.URL.Path, api_v0.PathKubernetesWorkloadResourceDefinitions):
			respondWithObjects(t, w, resourceDefinitions(definitionID))

		case r.Method == http.MethodGet && r.URL.Path == api_v0.PathKubernetesWorkloadDefinitions:
			require.Equal(t, definitionName, r.URL.Query().Get("name"))
			respondWithObject(t, w, api_v0.KubernetesWorkloadDefinition{
				Common:       api_v0.Common{ID: &definitionID},
				YAMLDocument: &yamlDoc,
			})

		case r.Method == http.MethodPut:
			var payload api_v0.KubernetesWorkloadInstance
			if err := json.NewDecoder(r.Body).Decode(&payload); err != nil {
				handlerErrCh <- fmt.Errorf("failed to decode PUT request body: %w", err)
				http.Error(w, err.Error(), http.StatusBadRequest)
				return
			}

			assert.Equal(t, &newOverlay, payload.KustomizeOverlay, "an explicitly-set new overlay value must be sent through, not silently replaced with the existing one")

			payload.ID = &existingID
			payload.CreatedAt = &createdAt
			respondWithObject(t, w, payload)

		default:
			err := fmt.Errorf("unexpected request: %s %s", r.Method, r.URL.String())
			handlerErrCh <- err
			http.Error(w, err.Error(), http.StatusMethodNotAllowed)
		}
	}))
	defer srv.Close()

	config := &KubernetesWorkloadInstanceConfig{
		KubernetesWorkloadInstance: KubernetesWorkloadInstanceValues{
			Name: &name,
			KubernetesWorkloadDefinition: &KubernetesWorkloadDefinitionValues{
				Name: &definitionName,
			},
			KustomizeOverlay: &newOverlay,
		},
	}

	_, err := config.Replace(&http.Client{}, strings.TrimPrefix(srv.URL, "http://"), name)

	select {
	case handlerErr := <-handlerErrCh:
		t.Fatalf("mock server handler error: %v", handlerErr)
	default:
	}

	require.NoError(t, err)
}

// validOverlay renders against baseManifests below.
const (
	baseManifests = "apiVersion: apps/v1\nkind: Deployment\nmetadata:\n  name: myapp\nspec:\n  replicas: 1\n"
	validOverlay  = "patches:\n  - target:\n      kind: Deployment\n      name: myapp\n" +
		"    patch: |-\n      apiVersion: apps/v1\n      kind: Deployment\n" +
		"      metadata:\n        name: myapp\n      spec:\n        replicas: 3\n"
	malformedOverlay = "patches:\n  - target:\n   kind: [unclosed\n"
	unrenderable     = "patches:\n  - target:\n      kind: Deployment\n      name: myapp\n"
	// invalid only against the real base: an empty one has nothing to apply
	// it to, so kustomize skips it and reports no error
	baseDependentOverlay = "patches:\n  - target:\n      kind: Deployment\n      name: myapp\n" +
		"    patch: |-\n      - op: replace\n        path: /spec/strategy/type\n        value: Recreate\n"
)

// definitionServer serves the records Create and Replace read, and records
// whether anything was written.
func definitionServer(t *testing.T, existing *api_v0.KubernetesWorkloadInstance, wrote *bool) *httptest.Server {
	t.Helper()

	definitionID, runtimeInstanceID := uint(1), uint(2)
	runtimeName, definitionName := "default-runtime", "test-definition"
	yamlDoc := baseManifests
	createdAt := time.Now()

	return httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		switch {
		case r.Method == http.MethodGet && strings.HasPrefix(r.URL.Path, api_v0.PathKubernetesRuntimeInstances):
			// by default, by name, or by ID - Replace resolves the runtime
			// through the last of those
			respondWithObject(t, w, api_v0.KubernetesRuntimeInstance{
				Common:   api_v0.Common{ID: &runtimeInstanceID},
				Instance: api_v0.Instance{Name: &runtimeName},
			})

		case r.Method == http.MethodGet && strings.HasPrefix(r.URL.Path, api_v0.PathKubernetesWorkloadResourceDefinitions):
			respondWithObjects(t, w, resourceDefinitions(definitionID))

		case r.Method == http.MethodGet && r.URL.Path == api_v0.PathKubernetesWorkloadDefinitions:
			require.Equal(t, definitionName, r.URL.Query().Get("name"))
			respondWithObject(t, w, api_v0.KubernetesWorkloadDefinition{
				Common:       api_v0.Common{ID: &definitionID},
				YAMLDocument: &yamlDoc,
			})

		case r.Method == http.MethodGet && strings.HasPrefix(r.URL.Path, api_v0.PathKubernetesWorkloadInstances):
			require.NotNil(t, existing, "no existing instance was set up for this test")
			respondWithObject(t, w, *existing)

		case r.Method == http.MethodPost || r.Method == http.MethodPut:
			*wrote = true
			var payload api_v0.KubernetesWorkloadInstance
			require.NoError(t, json.NewDecoder(r.Body).Decode(&payload))
			payload.CreatedAt = &createdAt
			payload.Status = util.Ptr("Pending")
			status := http.StatusOK
			if r.Method == http.MethodPost {
				status = http.StatusCreated
			}
			respondWithObjectStatus(t, w, payload, status)

		default:
			http.Error(w, "unexpected request "+r.URL.String(), http.StatusMethodNotAllowed)
		}
	}))
}

// TestKustomizeOverlayIsRejectedBeforeAnythingIsWritten covers where an
// unusable overlay is caught.
//
// The API stores it as opaque text and only the reconciler ever renders it, so
// an overlay that cannot produce resources is accepted, written, and then
// surfaces as a Kubernetes event on an object that already exists and will not
// reconcile. The caller has to go looking for a failure about input they wrote,
// which a CLI can reject outright - so the test is that nothing reaches the API
// at all, not merely that an error comes back.
func TestKustomizeOverlayIsRejectedBeforeAnythingIsWritten(t *testing.T) {
	name, definitionName := "test-instance", "test-definition"
	existingID, runtimeInstanceID, definitionID := uint(1), uint(2), uint(3)

	for _, testCase := range []struct {
		name    string
		overlay string
		message string
	}{
		{
			name:    "malformed overlay yaml",
			overlay: malformedOverlay,
			message: "invalid Kustomization",
		},
		{
			name:    "a patch kustomize cannot apply",
			overlay: unrenderable,
			message: "PatchTransformer",
		},
	} {
		t.Run(testCase.name+", on create", func(t *testing.T) {
			wrote := false
			srv := definitionServer(t, nil, &wrote)
			defer srv.Close()

			config := &KubernetesWorkloadInstanceConfig{
				KubernetesWorkloadInstance: KubernetesWorkloadInstanceValues{
					Name:                         &name,
					KubernetesWorkloadDefinition: &KubernetesWorkloadDefinitionValues{Name: &definitionName},
					KustomizeOverlay:             util.Ptr(testCase.overlay),
				},
			}

			_, err := config.Create(&http.Client{}, strings.TrimPrefix(srv.URL, "http://"))

			require.Error(t, err)
			assert.Contains(t, err.Error(), "invalid KustomizeOverlay")
			assert.Contains(t, err.Error(), testCase.message)
			assert.False(t, wrote, "the instance must not reach the API")
		})

		t.Run(testCase.name+", on replace", func(t *testing.T) {
			wrote := false
			existing := &api_v0.KubernetesWorkloadInstance{
				Common:                         api_v0.Common{ID: &existingID},
				Instance:                       api_v0.Instance{Name: &name},
				KubernetesRuntimeInstanceID:    &runtimeInstanceID,
				KubernetesWorkloadDefinitionID: &definitionID,
				Status:                         util.Ptr("Running"),
			}
			srv := definitionServer(t, existing, &wrote)
			defer srv.Close()

			config := &KubernetesWorkloadInstanceConfig{
				KubernetesWorkloadInstance: KubernetesWorkloadInstanceValues{
					Name:                         &name,
					KubernetesWorkloadDefinition: &KubernetesWorkloadDefinitionValues{Name: &definitionName},
					KustomizeOverlay:             util.Ptr(testCase.overlay),
				},
			}

			_, err := config.Replace(&http.Client{}, strings.TrimPrefix(srv.URL, "http://"), name)

			require.Error(t, err)
			assert.Contains(t, err.Error(), "invalid KustomizeOverlay")
			assert.False(t, wrote, "the replace must not reach the API")
		})
	}

	t.Run("a valid overlay is written", func(t *testing.T) {
		wrote := false
		srv := definitionServer(t, nil, &wrote)
		defer srv.Close()

		config := &KubernetesWorkloadInstanceConfig{
			KubernetesWorkloadInstance: KubernetesWorkloadInstanceValues{
				Name:                         &name,
				KubernetesWorkloadDefinition: &KubernetesWorkloadDefinitionValues{Name: &definitionName},
				KustomizeOverlay:             util.Ptr(validOverlay),
			},
		}

		created, err := config.Create(&http.Client{}, strings.TrimPrefix(srv.URL, "http://"))

		require.NoError(t, err)
		assert.True(t, wrote)
		assert.Equal(t, validOverlay, *created.KubernetesWorkloadInstance.KustomizeOverlay)
	})

	t.Run("no overlay is unaffected", func(t *testing.T) {
		wrote := false
		srv := definitionServer(t, nil, &wrote)
		defer srv.Close()

		config := &KubernetesWorkloadInstanceConfig{
			KubernetesWorkloadInstance: KubernetesWorkloadInstanceValues{
				Name:                         &name,
				KubernetesWorkloadDefinition: &KubernetesWorkloadDefinitionValues{Name: &definitionName},
			},
		}

		created, err := config.Create(&http.Client{}, strings.TrimPrefix(srv.URL, "http://"))

		require.NoError(t, err)
		assert.True(t, wrote)
		assert.Nil(t, created.KubernetesWorkloadInstance.KustomizeOverlay)
	})
}

// TestKustomizeOverlayIsValidatedAgainstTheDeployedBase covers which manifests
// an overlay is checked against.
//
// The controller renders it against the definition's stored resource
// definitions, and editing a definition's YAMLDocument does not regenerate
// those, so the two diverge in ordinary use. Checking against YAMLDocument
// would then answer a question nobody asked: it rejects an overlay that
// renders against what is actually deployed, blocking the creation or renaming
// of a healthy instance, and accepts one that does not, which is the failure
// this validation exists to prevent.
//
// Here the resource definitions carry spec.replicas and the YAMLDocument no
// longer does, and the overlay replaces that path.
func TestKustomizeOverlayIsValidatedAgainstTheDeployedBase(t *testing.T) {
	definitionID, runtimeInstanceID := uint(1), uint(2)
	name, definitionName, runtimeName := "test-instance", "test-definition", "default-runtime"
	// no spec.replicas, unlike the resource definitions
	staleYamlDoc := "apiVersion: apps/v1\nkind: Deployment\nmetadata:\n  name: myapp\n"
	overlay := "patches:\n  - target:\n      kind: Deployment\n      name: myapp\n" +
		"    patch: |-\n      - op: replace\n        path: /spec/replicas\n        value: 3\n"

	wrote := false
	createdAt := time.Now()
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		switch {
		case strings.HasPrefix(r.URL.Path, api_v0.PathKubernetesWorkloadResourceDefinitions):
			respondWithObjects(t, w, resourceDefinitions(definitionID))

		case strings.HasPrefix(r.URL.Path, api_v0.PathKubernetesWorkloadDefinitions):
			respondWithObject(t, w, api_v0.KubernetesWorkloadDefinition{
				Common:       api_v0.Common{ID: &definitionID},
				YAMLDocument: &staleYamlDoc,
			})

		case strings.HasPrefix(r.URL.Path, api_v0.PathKubernetesRuntimeInstances):
			respondWithObject(t, w, api_v0.KubernetesRuntimeInstance{
				Common:   api_v0.Common{ID: &runtimeInstanceID},
				Instance: api_v0.Instance{Name: &runtimeName},
			})

		case r.Method == http.MethodPost:
			wrote = true
			var payload api_v0.KubernetesWorkloadInstance
			require.NoError(t, json.NewDecoder(r.Body).Decode(&payload))
			payload.CreatedAt = &createdAt
			payload.Status = util.Ptr("Pending")
			respondWithObjectStatus(t, w, payload, http.StatusCreated)

		default:
			http.Error(w, "unexpected request "+r.URL.String(), http.StatusMethodNotAllowed)
		}
	}))
	defer srv.Close()

	config := &KubernetesWorkloadInstanceConfig{
		KubernetesWorkloadInstance: KubernetesWorkloadInstanceValues{
			Name:                         &name,
			KubernetesWorkloadDefinition: &KubernetesWorkloadDefinitionValues{Name: &definitionName},
			KustomizeOverlay:             &overlay,
		},
	}

	_, err := config.Create(&http.Client{}, strings.TrimPrefix(srv.URL, "http://"))

	require.NoError(t, err, "the overlay renders against the deployed base, so it must be accepted")
	assert.True(t, wrote, "the instance must reach the API")
}

// TestKustomizeOverlayWaitsForTheDefinitionsResources covers the window
// between a definition existing and its resources being written.
//
// A workload config creates the definition and the instance one after the
// other, while the resources are written by the definition's reconciler, so
// that window is the ordinary path rather than a race worth ignoring.
// Kustomize renders an empty base to no resources and reports no error, so
// reading the resources once would pass every overlay exactly where a
// hand-written one most needs checking.
func TestKustomizeOverlayWaitsForTheDefinitionsResources(t *testing.T) {
	previousAttempts, previousWait := resourceDefinitionAttempts, resourceDefinitionWaitSeconds
	resourceDefinitionAttempts, resourceDefinitionWaitSeconds = 3, 1
	defer func() {
		resourceDefinitionAttempts, resourceDefinitionWaitSeconds = previousAttempts, previousWait
	}()

	definitionID, runtimeInstanceID := uint(1), uint(2)
	name, definitionName, runtimeName := "test-instance", "test-definition", "default-runtime"
	yamlDoc := baseManifests

	// the definition's resources appear only after a delay, as its reconciler
	// writes them. The gate is wall-clock rather than a request count because
	// the client pages, so one call to it makes several requests.
	newServer := func(appearAfter time.Duration, wrote *bool) *httptest.Server {
		started := time.Now()
		createdAt := time.Now()

		return httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
			switch {
			case strings.HasPrefix(r.URL.Path, api_v0.PathKubernetesWorkloadResourceDefinitions):
				if time.Since(started) < appearAfter {
					respondWithObjects(t, w, nil)
					return
				}
				respondWithObjects(t, w, resourceDefinitions(definitionID))

			case strings.HasPrefix(r.URL.Path, api_v0.PathKubernetesWorkloadDefinitions):
				respondWithObject(t, w, api_v0.KubernetesWorkloadDefinition{
					Common:       api_v0.Common{ID: &definitionID},
					YAMLDocument: &yamlDoc,
				})

			case strings.HasPrefix(r.URL.Path, api_v0.PathKubernetesRuntimeInstances):
				respondWithObject(t, w, api_v0.KubernetesRuntimeInstance{
					Common:   api_v0.Common{ID: &runtimeInstanceID},
					Instance: api_v0.Instance{Name: &runtimeName},
				})

			case r.Method == http.MethodPost:
				*wrote = true
				var payload api_v0.KubernetesWorkloadInstance
				require.NoError(t, json.NewDecoder(r.Body).Decode(&payload))
				payload.CreatedAt = &createdAt
				payload.Status = util.Ptr("Pending")
				respondWithObjectStatus(t, w, payload, http.StatusCreated)

			default:
				http.Error(w, "unexpected request "+r.URL.String(), http.StatusMethodNotAllowed)
			}
		}))
	}

	configWith := func(overlay string) *KubernetesWorkloadInstanceConfig {
		return &KubernetesWorkloadInstanceConfig{
			KubernetesWorkloadInstance: KubernetesWorkloadInstanceValues{
				Name:                         &name,
				KubernetesWorkloadDefinition: &KubernetesWorkloadDefinitionValues{Name: &definitionName},
				KustomizeOverlay:             util.Ptr(overlay),
			},
		}
	}

	t.Run("an overlay only the real base rejects is caught", func(t *testing.T) {
		// against an empty base this renders without complaint, so reading
		// the resources once would accept it and leave it to fail in the
		// controller - the case this whole wait exists for
		wrote := false
		srv := newServer(1500*time.Millisecond, &wrote)
		defer srv.Close()

		_, err := configWith(baseDependentOverlay).Create(&http.Client{}, strings.TrimPrefix(srv.URL, "http://"))

		require.Error(t, err)
		assert.Contains(t, err.Error(), "invalid KustomizeOverlay")
		assert.False(t, wrote, "the instance must not reach the API")
	})

	t.Run("a valid overlay is written once the resources arrive", func(t *testing.T) {
		wrote := false
		srv := newServer(1500*time.Millisecond, &wrote)
		defer srv.Close()

		_, err := configWith(validOverlay).Create(&http.Client{}, strings.TrimPrefix(srv.URL, "http://"))

		require.NoError(t, err)
		assert.True(t, wrote)
	})

	t.Run("resources that never arrive say so rather than pass", func(t *testing.T) {
		wrote := false
		srv := newServer(time.Hour, &wrote)
		defer srv.Close()

		_, err := configWith(baseDependentOverlay).Create(&http.Client{}, strings.TrimPrefix(srv.URL, "http://"))

		require.Error(t, err)
		assert.Contains(t, err.Error(), "may not have reconciled")
		assert.False(t, wrote, "an unvalidated overlay must not reach the API")
	})
}

// namespaceOwnerServer serves what creating and replacing an instance reads,
// and keeps the instance each write sends.
func namespaceOwnerServer(
	t *testing.T,
	yamlDocument string,
	existing *api_v0.KubernetesWorkloadInstance,
) (string, *api_v0.KubernetesWorkloadInstance) {
	t.Helper()

	// answer each lookup by path, and an instance lookup by name
	written := &api_v0.KubernetesWorkloadInstance{}
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		switch {
		case r.Method != http.MethodGet:
			_ = json.NewDecoder(r.Body).Decode(written)
			response := *written
			response.ID = util.Ptr(uint(3))
			response.CreatedAt = util.Ptr(time.Now())
			status := http.StatusOK
			if r.Method == http.MethodPost {
				status = http.StatusCreated
			}
			respondWithObjectStatus(t, w, response, status)
		case strings.HasPrefix(r.URL.Path, api_v0.PathKubernetesRuntimeInstances):
			respondWithObject(t, w, api_v0.KubernetesRuntimeInstance{
				Common:   api_v0.Common{ID: util.Ptr(uint(2))},
				Instance: api_v0.Instance{Name: util.Ptr("my-runtime")},
			})
		case r.URL.Path == api_v0.PathKubernetesWorkloadDefinitions:
			respondWithObject(t, w, api_v0.KubernetesWorkloadDefinition{
				Common:       api_v0.Common{ID: util.Ptr(uint(1))},
				YAMLDocument: &yamlDocument,
			})
		case r.URL.Path == api_v0.PathKubernetesWorkloadInstances+"/42",
			r.URL.Path == api_v0.PathKubernetesWorkloadInstances && r.URL.Query().Get("name") == "owner":
			respondWithObject(t, w, api_v0.KubernetesWorkloadInstance{
				Common:   api_v0.Common{ID: util.Ptr(uint(42))},
				Instance: api_v0.Instance{Name: util.Ptr("owner")},
			})
		case r.URL.Path == api_v0.PathKubernetesWorkloadInstances && existing != nil:
			respondWithObject(t, w, *existing)
		default:
			http.Error(w, "unexpected request: "+r.URL.String(), http.StatusNotImplemented)
		}
	}))
	t.Cleanup(server.Close)

	return strings.TrimPrefix(server.URL, "http://"), written
}

// TestKubernetesWorkloadInstanceConfig_NamespaceOwner covers how a config
// names the instance whose namespace a new instance deploys into.
func TestKubernetesWorkloadInstanceConfig_NamespaceOwner(t *testing.T) {
	const deployment = "apiVersion: apps/v1\nkind: Deployment\nmetadata:\n  name: my-app\n"
	const namespace = "apiVersion: v1\nkind: Namespace\nmetadata:\n  name: my-app\n"
	newConfig := func(owner *KubernetesWorkloadInstanceValues) *KubernetesWorkloadInstanceConfig {
		return &KubernetesWorkloadInstanceConfig{
			KubernetesWorkloadInstance: KubernetesWorkloadInstanceValues{
				Name:                                util.Ptr("my-app"),
				KubernetesWorkloadDefinition:        &KubernetesWorkloadDefinitionValues{Name: util.Ptr("my-app")},
				NamespaceKubernetesWorkloadInstance: owner,
			},
		}
	}
	owner := &KubernetesWorkloadInstanceValues{Name: util.Ptr("owner")}

	t.Run("create resolves the owner by name", func(t *testing.T) {
		endpoint, written := namespaceOwnerServer(t, deployment, nil)
		created, err := newConfig(owner).Create(&http.Client{}, endpoint)
		require.NoError(t, err)
		require.Equal(t, util.Ptr(uint(42)), written.NamespaceKubernetesWorkloadInstanceID)
		require.Equal(t, owner, created.KubernetesWorkloadInstance.NamespaceKubernetesWorkloadInstance)
	})

	t.Run("create rejects manifests with a namespace of their own", func(t *testing.T) {
		endpoint, written := namespaceOwnerServer(t, namespace+"---\n"+deployment, nil)
		_, err := newConfig(owner).Create(&http.Client{}, endpoint)
		require.ErrorContains(t, err, "must not include a Namespace")
		require.Nil(t, written.Name, "nothing is written")
	})

	t.Run("an owner with no name is rejected", func(t *testing.T) {
		err := newConfig(&KubernetesWorkloadInstanceValues{}).Validate()
		require.ErrorContains(t, err, "NamespaceKubernetesWorkloadInstance.Name")
	})

	t.Run("replace keeps the owner when the config leaves it out", func(t *testing.T) {
		endpoint, written := namespaceOwnerServer(t, deployment, &api_v0.KubernetesWorkloadInstance{
			Common:                                api_v0.Common{ID: util.Ptr(uint(3))},
			Instance:                              api_v0.Instance{Name: util.Ptr("my-app")},
			KubernetesRuntimeInstanceID:           util.Ptr(uint(2)),
			KubernetesWorkloadDefinitionID:        util.Ptr(uint(1)),
			NamespaceKubernetesWorkloadInstanceID: util.Ptr(uint(42)),
		})
		replaced, err := newConfig(nil).Replace(&http.Client{}, endpoint, "my-app")
		require.NoError(t, err)
		require.Equal(t, util.Ptr(uint(42)), written.NamespaceKubernetesWorkloadInstanceID)
		require.Equal(t, owner, replaced.KubernetesWorkloadInstance.NamespaceKubernetesWorkloadInstance)
	})

	t.Run("get returns an error when the owner can't be read", func(t *testing.T) {
		// name an owner the server doesn't answer for
		endpoint, _ := namespaceOwnerServer(t, deployment, &api_v0.KubernetesWorkloadInstance{
			Common:                                api_v0.Common{ID: util.Ptr(uint(3))},
			Instance:                              api_v0.Instance{Name: util.Ptr("my-app")},
			NamespaceKubernetesWorkloadInstanceID: util.Ptr(uint(43)),
		})
		_, err := newConfig(nil).Get(&http.Client{}, endpoint)
		require.ErrorContains(t, err, "with ID 43 that owns the namespace")
	})

	t.Run("a defined instance passes the owner to its instance", func(t *testing.T) {
		// write the manifests the config points to
		yamlPath := filepath.Join(t.TempDir(), "my-app.yaml")
		require.NoError(t, os.WriteFile(yamlPath, []byte(deployment), 0o600))
		endpoint, written := namespaceOwnerServer(t, deployment, nil)
		config := &KubernetesWorkloadConfig{KubernetesWorkload: KubernetesWorkloadValues{
			Name:                                util.Ptr("my-app"),
			YAMLDocument:                        &yamlPath,
			WorkloadConfigPath:                  util.Ptr(""),
			NamespaceKubernetesWorkloadInstance: owner,
		}}

		// the owner reaches the API and comes back in the config
		created, err := config.Create(&http.Client{}, endpoint)
		require.NoError(t, err)
		require.Equal(t, util.Ptr(uint(42)), written.NamespaceKubernetesWorkloadInstanceID)
		require.Len(t, *created, 1)
		require.Equal(t, owner, (*created)[0].KubernetesWorkload.NamespaceKubernetesWorkloadInstance)
	})
}
