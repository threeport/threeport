package v0

import (
	"context"
	"fmt"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"

	"github.com/stretchr/testify/require"
	k8serrors "k8s.io/apimachinery/pkg/api/errors"
	"k8s.io/apimachinery/pkg/api/meta"
	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"
	"k8s.io/apimachinery/pkg/apis/meta/v1/unstructured"
	"k8s.io/apimachinery/pkg/runtime"
	"k8s.io/apimachinery/pkg/runtime/schema"
	"k8s.io/client-go/dynamic"
	dynamicfake "k8s.io/client-go/dynamic/fake"

	api "github.com/threeport/threeport/pkg/api/v0"
	client_lib "github.com/threeport/threeport/pkg/client/lib/v0"
	client "github.com/threeport/threeport/pkg/client/v0"
	installer "github.com/threeport/threeport/pkg/threeport-installer/v0"
	util "github.com/threeport/threeport/pkg/util/v0"
)

// TestModuleInstallDelegatesOnlyFromARoot checks the root and direct install split.
func TestModuleInstallDelegatesOnlyFromARoot(t *testing.T) {
	rootID := uint(1)
	parent := uint(9)
	root := &api.ControlPlaneInstance{Common: api.Common{ID: &rootID}, Name: util.Ptr("root")}
	child := &api.ControlPlaneInstance{
		Common:                       api.Common{ID: util.Ptr(uint(2))},
		Name:                         util.Ptr("primary"),
		ParentControlPlaneInstanceID: &parent,
	}

	// a root naming another control plane records the install for the controller
	delegates, err := moduleInstallDelegates(root, "primary")
	require.NoError(t, err)
	require.True(t, delegates)

	// a root with no other name installs on itself
	delegates, err = moduleInstallDelegates(root, "")
	require.NoError(t, err)
	require.False(t, delegates)
	delegates, err = moduleInstallDelegates(root, "root")
	require.NoError(t, err)
	require.False(t, delegates)

	// a child connection installs on itself
	delegates, err = moduleInstallDelegates(child, "")
	require.NoError(t, err)
	require.False(t, delegates)
	delegates, err = moduleInstallDelegates(child, "primary")
	require.NoError(t, err)
	require.False(t, delegates)
	delegates, err = moduleInstallDelegates(child, "other")
	require.NoError(t, err)
	require.False(t, delegates)
}

// TestInstallThroughControllerSkipsRejectionInInstallJob asserts the controller's install job
// installs on the child it is connected to instead of being rejected.
func TestInstallThroughControllerSkipsRejectionInInstallJob(t *testing.T) {
	// mark the process as the controller's install job
	t.Setenv(installer.ModuleInstallJobEnv, "true")

	// the call returns before it contacts any API, so no client is needed
	delegated, err := InstallThroughController(nil, "", "", "", "module", "ns", "tag")
	require.NoError(t, err)
	require.False(t, delegated)
}

// stagedSecret returns the install config an attempt staged, and whether it is there.
func stagedSecret(t *testing.T, kubeClient dynamic.Interface, ns, kebab, inputsID string) (string, bool) {
	t.Helper()

	return secretContents(t, kubeClient, ns, installer.ModuleInstallInputsSecretName(kebab, ns, inputsID))
}

// storedSecret returns the module's stored install config, and whether it is there.
func storedSecret(t *testing.T, kubeClient dynamic.Interface, ns, kebab string) (string, bool) {
	t.Helper()

	return secretContents(t, kubeClient, ns, installer.ModuleInputsSecretName(kebab))
}

func secretContents(t *testing.T, kubeClient dynamic.Interface, ns, name string) (string, bool) {
	t.Helper()

	secret, err := kubeClient.Resource(schema.GroupVersionResource{Version: "v1", Resource: "secrets"}).
		Namespace(ns).Get(context.TODO(), name, metav1.GetOptions{})
	if k8serrors.IsNotFound(err) {
		return "", false
	}
	require.NoError(t, err)
	data, _, err := unstructured.NestedString(secret.Object, "data", installer.ModuleInputsKey)
	require.NoError(t, err)
	decoded, err := util.Base64Decode(data)
	require.NoError(t, err)

	return decoded, true
}

func inputsMapper() meta.RESTMapper {
	mapper := meta.NewDefaultRESTMapper([]schema.GroupVersion{{Version: "v1"}})
	mapper.Add(schema.GroupVersionKind{Version: "v1", Kind: "Secret"}, meta.RESTScopeNamespace)

	return mapper
}

type regionConfig struct {
	Region string `json:"region"`
}

// TestADelegatedInstallStagesTheConfigTheUserSupplied covers a file or a flag:
// the config is staged for the request, and the module's stored config, which
// the install replaces once it succeeds, is left as it was.
func TestADelegatedInstallStagesTheConfigTheUserSupplied(t *testing.T) {
	kubeClient := dynamicfake.NewSimpleDynamicClient(runtime.NewScheme())
	require.NoError(t, installer.StoreModuleInstallInputs(kubeClient, inputsMapper(), "child", "widget", &regionConfig{Region: "old"}))

	staged, err := writeDelegatedInputs(
		kubeClient, inputsMapper(), "child", "widget", "attempt-1",
		&ModuleInstallInputs{Config: &regionConfig{Region: "new"}, Supplied: true},
	)

	require.NoError(t, err)
	require.True(t, staged)
	contents, found := stagedSecret(t, kubeClient, "child", "widget", "attempt-1")
	require.True(t, found)
	require.Contains(t, contents, "new")
	stored, _ := storedSecret(t, kubeClient, "child", "widget")
	require.Contains(t, stored, "old", "the stored config changes only when an install succeeds")
}

// TestADelegatedInstallStartsFromTheStoredConfigWhenTheUserSuppliedNone covers a
// repeat install with no file or flags: nothing is staged, so the job uses the
// config the module has, but a module with none gets the defaults.
func TestADelegatedInstallStartsFromTheStoredConfigWhenTheUserSuppliedNone(t *testing.T) {
	const inputsID = "attempt-1"
	inputs := &ModuleInstallInputs{Config: &regionConfig{Region: "default"}}

	// a module with none gets the defaults
	kubeClient := dynamicfake.NewSimpleDynamicClient(runtime.NewScheme())
	staged, err := writeDelegatedInputs(kubeClient, inputsMapper(), "child", "widget", inputsID, inputs)
	require.NoError(t, err)
	require.True(t, staged)
	contents, found := stagedSecret(t, kubeClient, "child", "widget", inputsID)
	require.True(t, found)
	require.Contains(t, contents, "default")

	// a module with one keeps it
	kubeClient = dynamicfake.NewSimpleDynamicClient(runtime.NewScheme())
	require.NoError(t, installer.StoreModuleInstallInputs(kubeClient, inputsMapper(), "child", "widget", &regionConfig{Region: "kept"}))
	staged, err = writeDelegatedInputs(kubeClient, inputsMapper(), "child", "widget", inputsID, inputs)
	require.NoError(t, err)
	require.False(t, staged)
	_, found = stagedSecret(t, kubeClient, "child", "widget", inputsID)
	require.False(t, found)
}

// TestConcurrentDelegatedInstallsStageSeparateConfigs covers two installs of one
// module that both read an empty request, for the same image or another.  The API
// server accepts one and refuses the other, but both have written their config by
// then.  Each wrote to a Secret named for its own ID, so the refused one's
// settings and token are not in the accepted one's, and it can remove its own.
func TestConcurrentDelegatedInstallsStageSeparateConfigs(t *testing.T) {
	const accepted, refused = "attempt-accepted", "attempt-refused"
	kubeClient := dynamicfake.NewSimpleDynamicClient(runtime.NewScheme())
	target := &ControlPlaneTarget{
		Instance: &api.ControlPlaneInstance{Name: util.Ptr("child"), Namespace: util.Ptr("child")},
		Kube:     kubeClient,
		Mapper:   util.Ptr(inputsMapper()),
	}
	module := &api.ModuleApi{Name: util.Ptr("m.io/widget-module-api")}

	_, err := stageDelegatedInputsFor(t, target, module, accepted, "accepted-token")
	require.NoError(t, err)
	discardRefused, err := stageDelegatedInputsFor(t, target, module, refused, "refused-token")
	require.NoError(t, err)

	acceptedConfig, found := stagedSecret(t, kubeClient, "child", "widget", accepted)
	require.True(t, found)
	require.Contains(t, acceptedConfig, "accepted-token")
	require.NotContains(t, acceptedConfig, "refused-token")

	// the refused install removes only its own
	discardRefused()
	_, found = stagedSecret(t, kubeClient, "child", "widget", refused)
	require.False(t, found, "the refused install left its config behind")
	acceptedConfig, found = stagedSecret(t, kubeClient, "child", "widget", accepted)
	require.True(t, found, "the refused install removed the accepted one's config")
	require.Contains(t, acceptedConfig, "accepted-token")
}

func stageDelegatedInputsFor(
	t *testing.T, target *ControlPlaneTarget, module *api.ModuleApi, inputsID, region string,
) (func(), error) {
	t.Helper()

	staged, discard, err := stageDelegatedInputs(
		target, nil, "", "", module, inputsID,
		&ModuleInstallInputs{Config: &regionConfig{Region: region}, Supplied: true},
	)
	if err == nil {
		require.True(t, staged)
	}

	return discard, err
}

// TestEveryDelegatedInstallAttemptGetsItsOwnID covers the ID a request carries.
// Two attempts with the same module, image and namespace stage different Secrets,
// so a config an attempt left behind without recording its request has an ID no
// later request carries.
func TestEveryDelegatedInstallAttemptGetsItsOwnID(t *testing.T) {
	first, err := installer.NewModuleInstallInputsID()
	require.NoError(t, err)
	second, err := installer.NewModuleInstallInputsID()
	require.NoError(t, err)

	require.NotEmpty(t, first)
	require.NotEqual(t, first, second)
	require.NotEqual(t,
		installer.ModuleInstallInputsSecretName("widget", "child", first),
		installer.ModuleInstallInputsSecretName("widget", "child", second),
	)
}

// TestARefusedRequestReachesTheCallerAsAConflict covers the signal a delegated
// install removes its staged config on: the API server's refusal of a second
// request comes back as client_lib.ErrConflict.
func TestARefusedRequestReachesTheCallerAsAConflict(t *testing.T) {
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Content-Type", "application/json")
		w.WriteHeader(http.StatusConflict)
		fmt.Fprint(w, `{"Status":{"Code":409,"Message":"Conflict","Error":"`+api.ErrModuleInstallPending.Error()+`"}}`)
	}))
	t.Cleanup(server.Close)

	_, err := client.UpdateControlPlaneInstance(
		server.Client(), strings.TrimPrefix(server.URL, "http://"),
		&api.ControlPlaneInstance{Common: api.Common{ID: util.Ptr(uint(2))}, Name: util.Ptr("child")},
	)

	require.ErrorIs(t, err, client_lib.ErrConflict)
}

// TestARefusedDelegatedInstallStoresNothing covers a request made while another
// is pending: it is refused before the config is written, so the config the
// running install uses is not replaced.
func TestARefusedDelegatedInstallStoresNothing(t *testing.T) {
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Content-Type", "application/json")
		fmt.Fprint(w, `{"Data":[{"ID":2,"Name":"child","IsSelf":false,"ParentControlPlaneInstanceID":1,`+
			`"ApiServerEndpoint":"child.example:443","ModuleInstall":"m.io/widget-module-api ns tag"}]}`)
	}))
	t.Cleanup(server.Close)

	err := InstallModuleWithInputs(
		server.Client(), strings.TrimPrefix(server.URL, "http://"), "", "child",
		"m.io/widget-module-api", "ns", "tag",
		&ModuleInstallInputs{Config: struct{}{}, Supplied: true}, "",
	)

	require.ErrorIs(t, err, api.ErrModuleInstallPending)
}

// TestADelegatedInstallIsRefusedDuringAnUninstall covers a request for a module
// the child is still uninstalling: it is refused before anything is recorded.  A
// child whose API doesn't answer still takes the request, since its install job
// checks again.
func TestADelegatedInstallIsRefusedDuringAnUninstall(t *testing.T) {
	for name, test := range map[string]struct {
		flag     string
		answers  bool
		recorded bool
	}{
		"being uninstalled":        {flag: "true", answers: true},
		"installed":                {flag: "false", answers: true, recorded: true},
		"the child doesn't answer": {recorded: true},
	} {
		t.Run(name, func(t *testing.T) {
			child := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
				w.Header().Set("Content-Type", "application/json")
				fmt.Fprint(w, `{"Data":[{"ID":5,"Name":"m.io/widget-module-api","UninstallStarted":`+test.flag+`}]}`)
			}))
			t.Cleanup(child.Close)
			if !test.answers {
				child.Close()
			}

			recorded := false
			parent := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
				w.Header().Set("Content-Type", "application/json")
				recorded = recorded || r.Method == http.MethodPatch
				fmt.Fprint(w, `{"Data":[{"ID":2,"Name":"child","IsSelf":false,"ParentControlPlaneInstanceID":1,`+
					`"ApiServerEndpoint":"`+strings.TrimPrefix(child.URL, "http://")+`"}]}`)
			}))
			t.Cleanup(parent.Close)

			err := InstallModuleWithInputs(
				parent.Client(), strings.TrimPrefix(parent.URL, "http://"), "", "child",
				"m.io/widget-module-api", "ns", "tag", nil, "",
			)

			require.Equal(t, test.recorded, recorded)
			if test.recorded {
				require.NoError(t, err)
			} else {
				require.ErrorIs(t, err, installer.ErrModuleUninstalling)
			}
		})
	}
}
