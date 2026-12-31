package v0

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"net/http"
	"net/http/httptest"
	"path"
	"strconv"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/stretchr/testify/require"
	"k8s.io/apimachinery/pkg/api/meta"
	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"
	"k8s.io/apimachinery/pkg/apis/meta/v1/unstructured"
	"k8s.io/apimachinery/pkg/runtime"
	"k8s.io/apimachinery/pkg/runtime/schema"
	dynamicfake "k8s.io/client-go/dynamic/fake"
	k8stesting "k8s.io/client-go/testing"

	apiserver_lib "github.com/threeport/threeport/pkg/api-server/lib/v0"
	api "github.com/threeport/threeport/pkg/api/v0"
	util "github.com/threeport/threeport/pkg/util/v0"
)

const (
	uninstallTestPlane     = "primary-test"
	uninstallTestNamespace = "threeport-example"
	uninstallTestApi       = "threeport-example-api-server"
	uninstallTestCtl       = "threeport-example-widget-controller"
	uninstallTestName      = "module.example.io/example-module-api"
)

// errInterrupted is what every call after an interruption returns.
var errInterrupted = errors.New("interrupted")

// uninstallWorld is a control plane with a module on it: a fake cluster and a
// fake Threeport API that share one counter of the changes made to them, so a
// test can stop an uninstall at any one of them.
type uninstallWorld struct {
	t    *testing.T
	kube *dynamicfake.FakeDynamicClient

	mu sync.Mutex

	// the module APIs, and the records that belong to them, by path
	apis    []api.ModuleApi
	records map[string][]uint

	// the module's objects
	widgets []testWidget

	// the number of changes made, and the one that fails.  When down is set,
	// every call after it fails too, as if the uninstall had been killed
	changes int
	failAt  int
	down    bool
	broken  bool

	// if true, the API drops UninstallStarted, as one that predates it does
	oldApi bool

	// called with the lock held each time the module's objects are listed
	onList func()

	// whether the flag was set each time the module's objects were listed
	listedWithFlag []bool

	// what the hooks saw
	hooks *uninstallTestHooks

	// if true, the Job that drops the tables fails
	tablesFail bool

	// if true, the Job that drops the tables doesn't finish
	tablesRun bool

	// what modules registered, listed a record at a time when a request asks for
	// every module's
	registered []api.ModuleObject
	routes     []api.ModuleApiRoute

	// the objects served at each path the plugin has no client for.  Any other
	// path is one no module serves
	served map[string][]testWidget

	// the paths the API server that answers has no route for yet
	unrouted map[string]bool
}

// register adds a type to what a module registered, with the routes the SDK
// generates for it.
func (w *uninstallWorld) register(moduleApiID uint, version, name, plural string) {
	w.registered = append(w.registered, api.ModuleObject{
		Name: util.Ptr(name), Version: util.Ptr(version), ModuleApiID: util.Ptr(moduleApiID),
	})
	if plural == "" {
		return
	}
	for _, routePath := range []string{"/" + plural + "/versions", "/" + version + "/" + plural} {
		w.routes = append(w.routes, api.ModuleApiRoute{
			Path: util.Ptr(fmt.Sprintf("/module-%d%s", moduleApiID, routePath)), ModuleApiID: util.Ptr(moduleApiID),
		})
	}
}

// page writes the one record a request's cursor points at.
func page[T any](t *testing.T, rw http.ResponseWriter, r *http.Request, records []T) {
	t.Helper()
	cursor, _ := strconv.Atoi(r.URL.Query().Get("cursor"))
	if cursor > 0 && r.URL.Query().Get("queryid") != "query 1" {
		t.Errorf("a later page was requested without the query it belongs to: %s", r.URL.RawQuery)
	}
	response := apiserver_lib.Response{}
	if cursor < len(records) {
		response.Data = []apiserver_lib.Object{records[cursor]}
	}
	if cursor+1 < len(records) {
		response.Meta.Pagination = apiserver_lib.Pagination{
			HasMore: true, NextCursor: uint(cursor + 1), QueryId: "query 1",
		}
	}
	if err := json.NewEncoder(rw).Encode(response); err != nil {
		t.Errorf("failed to encode response: %v", err)
	}
}

// testWidget is an object the module serves.
type testWidget struct {
	api.Common
	Name              *string
	DeletionScheduled *time.Time
}

// uninstallTestHooks records the calls made to it.
type uninstallTestHooks struct {
	ModuleInstallHooksBase
	config *uninstallTestConfig
	refuse error
	onPre  func()
	onPost func()
	pre    []ModuleInstallContext
	post   []ModuleInstallContext
}

type uninstallTestConfig struct {
	Region string `json:"region"`
}

func (h *uninstallTestHooks) Config() any { return h.config }

func (h *uninstallTestHooks) PreUninstall(ctx *ModuleInstallContext) error {
	h.pre = append(h.pre, *ctx)
	if h.onPre != nil {
		h.onPre()
	}

	return h.refuse
}

func (h *uninstallTestHooks) PostUninstall(ctx *ModuleInstallContext) error {
	h.post = append(h.post, *ctx)
	if h.onPost != nil {
		h.onPost()
	}

	return nil
}

// newUninstallWorld returns a control plane with an installed, running module.
func newUninstallWorld(t *testing.T) *uninstallWorld {
	t.Helper()
	setForTest(t, &moduleUninstallSettle, 0)
	setForTest(t, &moduleTablesPollInterval, 0)
	setForTest(t, &restoreWritersPollInterval, time.Millisecond)
	setForTest(t, &uninstallHoldRenewal, time.Hour)
	setForTest(t, &uninstallHoldTimeout, 2*time.Millisecond)
	setForTest(t, &uninstallHoldPoll, time.Millisecond)

	w := &uninstallWorld{t: t, hooks: &uninstallTestHooks{config: &uninstallTestConfig{Region: "default"}}}
	module := testModuleApiWithEndpoint(7, uninstallTestName, uninstallTestApi, uninstallTestNamespace)
	module.ImageNamespace, module.ImageTag = util.Ptr("registry.example"), util.Ptr("v1.2.3")
	w.apis = []api.ModuleApi{testModuleApi(1, "threeport", true), module}
	w.records = map[string][]uint{
		api.PathModuleObjects:     {11, 12},
		api.PathModuleControllers: {21},
		api.PathModuleApiRoutes:   {31, 32, 33},
	}

	namespace := testModuleNamespace(uninstallTestNamespace, "uid-1")
	namespace.SetLabels(map[string]string{ModuleNamespaceOwnerLabel: uninstallTestPlane})
	objects := []runtime.Object{
		testModuleNamespace(uninstallTestPlane, "uid-plane"),
		namespace,
		uninstallTestDeployment(uninstallTestApi),
		uninstallTestDeployment(uninstallTestCtl),
		ComponentDisruptionBudget(uninstallTestNamespace, uninstallTestApi),
		ModuleDatabasePolicy(uninstallTestPlane, namespace, uninstallTestApi, map[string]string{"app.kubernetes.io/name": uninstallTestApi}),
		uninstallTestSecret(ModuleInputsSecretName("example"), map[string]string{ModuleInputsKey: "region: stored\nremoved: field\n"}),
	}
	for _, name := range ModuleCopiedSecretNames() {
		objects = append(objects, uninstallTestSecret(name, map[string]string{"key": "value"}))
	}
	w.kube = testKubeClient(objects...)

	// end the Job that drops the tables, as its pod would
	w.kube.PrependReactor("create", "jobs", func(action k8stesting.Action) (bool, runtime.Object, error) {
		job := action.(k8stesting.CreateAction).GetObject().(*unstructured.Unstructured)
		if w.tablesRun {
			return false, nil, nil
		}
		if w.tablesFail {
			return false, nil, unstructured.SetNestedSlice(job.Object, []interface{}{
				map[string]interface{}{"type": "Failed", "status": "True"},
			}, "status", "conditions")
		}

		return false, nil, unstructured.SetNestedField(job.Object, int64(1), "status", "succeeded")
	})
	w.kube.PrependReactor("*", "*", func(action k8stesting.Action) (bool, runtime.Object, error) {
		changes := action.GetVerb() != "get" && action.GetVerb() != "list"
		if err := w.count(changes); err != nil {
			return true, nil, err
		}

		return false, nil, nil
	})

	return w
}

// setForTest sets a package variable until the test ends.
func setForTest[T any](t *testing.T, variable *T, value T) {
	t.Helper()
	before := *variable
	*variable = value
	t.Cleanup(func() { *variable = before })
}

// uninstallTestSecret returns a Secret in the control plane's namespace.
func uninstallTestSecret(name string, contents map[string]string) *unstructured.Unstructured {
	data := map[string]interface{}{}
	for key, value := range contents {
		data[key] = util.Base64Encode(value)
	}

	return &unstructured.Unstructured{Object: map[string]interface{}{
		"apiVersion": "v1",
		"kind":       "Secret",
		"metadata":   map[string]interface{}{"name": name, "namespace": uninstallTestPlane},
		"data":       data,
	}}
}

// uninstallTestDeployment returns a deployment as the generated installer creates
// one, with the replica count a backup recorded.
func uninstallTestDeployment(name string) *unstructured.Unstructured {
	labels := map[string]interface{}{"app.kubernetes.io/name": name}

	return &unstructured.Unstructured{Object: map[string]interface{}{
		"apiVersion": "apps/v1",
		"kind":       "Deployment",
		"metadata": map[string]interface{}{
			"name":        name,
			"namespace":   uninstallTestNamespace,
			"annotations": map[string]interface{}{replicasBeforeRestoreAnnotation: "2"},
		},
		"spec": map[string]interface{}{
			"replicas": int64(2),
			"selector": map[string]interface{}{"matchLabels": labels},
			"template": map[string]interface{}{
				"metadata": map[string]interface{}{"labels": labels},
				"spec": map[string]interface{}{
					"affinity": map[string]interface{}{"podAntiAffinity": map[string]interface{}{}},
					"initContainers": []interface{}{
						map[string]interface{}{"name": "db-init", "image": "cockroach"},
						map[string]interface{}{
							"name":         "database-migrator",
							"image":        "registry.example/threeport-example-database-migrator:v1.2.3",
							"command":      []interface{}{"/database-migrator"},
							"args":         []interface{}{"-env-file=/etc/threeport/env", "up"},
							"volumeMounts": []interface{}{map[string]interface{}{"name": "api-config", "mountPath": "/etc/threeport/"}},
						},
					},
					"containers":       []interface{}{map[string]interface{}{"name": "api-server"}},
					"volumes":          []interface{}{map[string]interface{}{"name": "api-config"}},
					"imagePullSecrets": []interface{}{map[string]interface{}{"name": "pull"}},
				},
			},
		},
	}}
}

// count counts a change and fails the one the test chose.
func (w *uninstallWorld) count(change bool) error {
	w.mu.Lock()
	defer w.mu.Unlock()
	if w.broken {
		return errInterrupted
	}
	if !change {
		return nil
	}
	w.changes++
	if w.changes == w.failAt {
		w.broken = w.down

		return errInterrupted
	}

	return nil
}

// module returns the module's registration, or nil once it is deleted.
func (w *uninstallWorld) module() *api.ModuleApi {
	for i := range w.apis {
		if *w.apis[i].Name == uninstallTestName {
			return &w.apis[i]
		}
	}

	return nil
}

// serve starts the Threeport API and returns a client and its address.
func (w *uninstallWorld) serve() (*http.Client, string) {
	server := httptest.NewServer(http.HandlerFunc(func(rw http.ResponseWriter, r *http.Request) {
		rw.Header().Set("Content-Type", "application/json")
		if err := w.count(r.Method != http.MethodGet); err != nil {
			respond(w.t, rw, http.StatusInternalServerError, nil)

			return
		}
		w.mu.Lock()
		defer w.mu.Unlock()
		id64, _ := strconv.ParseUint(path.Base(r.URL.Path), 10, 64)
		id := uint(id64)

		switch {
		case r.URL.Path == api.PathModuleApis:
			var data []apiserver_lib.Object
			for i := range w.apis {
				data = append(data, w.apis[i])
			}
			respond(w.t, rw, http.StatusOK, data)
		case strings.HasPrefix(r.URL.Path, api.PathModuleApis+"/"):
			for i := range w.apis {
				if *w.apis[i].ID != id {
					continue
				}
				module := w.apis[i]
				switch r.Method {
				case http.MethodPatch:
					var patch map[string]interface{}
					if err := json.NewDecoder(r.Body).Decode(&patch); err != nil {
						w.t.Errorf("failed to decode patch: %v", err)
					}
					if len(patch) != 1 {
						w.t.Errorf("the uninstall sent more than its flag: %v", patch)
					}
					if !w.oldApi {
						started, _ := patch["UninstallStarted"].(bool)
						w.apis[i].UninstallStarted = &started
						module = w.apis[i]
					}
				case http.MethodDelete:
					for recordPath, ids := range w.records {
						if len(ids) > 0 {
							w.t.Errorf("the module API was deleted before its %s", recordPath)
						}
					}
					w.apis = append(w.apis[:i:i], w.apis[i+1:]...)
				}
				respond(w.t, rw, http.StatusOK, []apiserver_lib.Object{module})

				return
			}
			respond(w.t, rw, http.StatusNotFound, nil)
		default:
			w.serveRecords(rw, r, id)
		}
	}))
	w.t.Cleanup(server.Close)

	return &http.Client{}, strings.TrimPrefix(server.URL, "http://")
}

// serveRecords serves the records that belong to the module API, two at a time.
func (w *uninstallWorld) serveRecords(rw http.ResponseWriter, r *http.Request, id uint) {
	if w.unrouted[r.URL.Path] {
		rw.WriteHeader(http.StatusNotFound)
		_, _ = rw.Write([]byte(`{"message":"Not Found"}`))

		return
	}
	if r.Method == http.MethodGet && !r.URL.Query().Has("moduleapiid") {
		switch objects, served := w.served[r.URL.Path]; {
		case r.URL.Path == api.PathModuleObjects:
			page(w.t, rw, r, w.registered)

			return
		case r.URL.Path == api.PathModuleApiRoutes:
			page(w.t, rw, r, w.routes)

			return
		case served:
			rw.Header().Set(api.ModuleAnsweredHeader, "true")
			page(w.t, rw, r, objects)

			return
		case strings.HasPrefix(r.URL.Path, "/module-"):
			// a module's API server answers as Echo does for a path it lacks
			rw.Header().Set(api.ModuleAnsweredHeader, "true")
			rw.WriteHeader(http.StatusNotFound)
			_, _ = rw.Write([]byte(`{"message":"Not Found"}`))

			return
		}
	}
	for recordPath := range w.records {
		if !strings.HasPrefix(r.URL.Path, recordPath) {
			continue
		}
		if r.Method == http.MethodDelete {
			var kept []uint
			for _, have := range w.records[recordPath] {
				if have != id {
					kept = append(kept, have)
				}
			}
			w.records[recordPath] = kept
			respond(w.t, rw, http.StatusOK, []apiserver_lib.Object{api.Common{ID: &id}})

			return
		}
		if query := r.URL.Query().Get("moduleapiid"); r.URL.Query().Has("moduleapiid") && query != "7" {
			w.t.Errorf("unexpected query %s", r.URL.RawQuery)
		}
		data := []apiserver_lib.Object{}
		for i, have := range w.records[recordPath] {
			if i >= 2 {
				break
			}
			if recordPath == api.PathModuleControllers {
				data = append(data, api.ModuleController{
					Common:         api.Common{ID: util.Ptr(have)},
					DeploymentName: util.Ptr(uninstallTestNamespace + "/" + uninstallTestCtl),
					ModuleApiID:    util.Ptr(uint(7)),
				})
				continue
			}
			data = append(data, api.Common{ID: util.Ptr(have)})
		}
		respond(w.t, rw, http.StatusOK, data)

		return
	}
	w.t.Errorf("unexpected request %s %s", r.Method, r.URL.Path)
	respond(w.t, rw, http.StatusNotFound, nil)
}

// respond writes an API response.
func respond(t *testing.T, rw http.ResponseWriter, code int, data []apiserver_lib.Object) {
	t.Helper()
	rw.WriteHeader(code)
	response := apiserver_lib.Response{Data: data}
	response.Status.Code = code
	response.Status.Error = http.StatusText(code)
	if err := json.NewEncoder(rw).Encode(response); err != nil {
		t.Errorf("failed to encode response: %v", err)
	}
}

// uninstallTestMapper returns a mapper for the kinds an uninstall uses.
func uninstallTestMapper() meta.RESTMapper {
	mapper := testPolicyMapper().(*meta.DefaultRESTMapper)
	mapper.Add(schema.GroupVersionKind{Version: "v1", Kind: "Secret"}, meta.RESTScopeNamespace)

	return mapper
}

// uninstall returns an uninstall of the module, as the generated installer builds
// it.  Its objects can be listed only while the module's API server runs.
func (w *uninstallWorld) uninstall() ModuleUninstall {
	apiClient, apiEndpoint := w.serve()
	mapper := uninstallTestMapper()

	return ModuleUninstall{
		Module:          "example",
		ModuleApiName:   uninstallTestName,
		ApiServerName:   uninstallTestApi,
		ControllerNames: []string{uninstallTestCtl},
		Objects: []ModuleObjectType{ModuleObjects("v0.Widget", func(*http.Client, string) (*[]testWidget, error) {
			if w.replicas(uninstallTestApi) == 0 {
				return nil, errors.New("the module API is stopped")
			}
			w.mu.Lock()
			defer w.mu.Unlock()
			if w.broken {
				return nil, errInterrupted
			}
			w.listedWithFlag = append(w.listedWithFlag, boolSet(w.module().UninstallStarted))
			if w.onList != nil {
				w.onList()
			}
			widgets := w.widgets

			return &widgets, nil
		})},
		Hooks: w.hooks,
		Context: &ModuleInstallContext{
			KubeClient:            w.kube,
			KubeRestMapper:        &mapper,
			ApiClient:             apiClient,
			ApiEndpoint:           apiEndpoint,
			ControlPlaneNamespace: uninstallTestPlane,
		},
	}
}

// exists reports whether an object is in the cluster, whatever calls fail.
func (w *uninstallWorld) exists(resource schema.GroupVersionResource, namespace, name string) bool {
	_, err := w.kube.Tracker().Get(resource, namespace, name)

	return err == nil
}

// replicas returns a deployment's replica count, or 0 when it isn't there.
func (w *uninstallWorld) replicas(name string) int64 {
	object, err := w.kube.Tracker().Get(deploymentGVR, uninstallTestNamespace, name)
	if err != nil {
		return 0
	}
	count, _, _ := unstructured.NestedInt64(object.(*unstructured.Unstructured).Object, "spec", "replicas")

	return count
}

// requireUntouched checks that the module runs and accepts new objects, as it did
// before an uninstall was refused.
func (w *uninstallWorld) requireUntouched() {
	w.t.Helper()
	require.NotNil(w.t, w.module())
	require.False(w.t, boolSet(w.module().UninstallStarted), "objects can't be created after the refusal")
	require.False(w.t, w.exists(moduleConfigMapGVR, uninstallTestPlane, moduleUninstallName("example")))
	require.Equal(w.t, int64(2), w.replicas(uninstallTestApi))
	require.Equal(w.t, int64(2), w.replicas(uninstallTestCtl))
	require.True(w.t, w.exists(namespaceGVR, "", uninstallTestNamespace))
}

// requireRemoved checks that nothing of the module is left.
func (w *uninstallWorld) requireRemoved() {
	w.t.Helper()
	require.Nil(w.t, w.module(), "the module API is still registered")
	for recordPath, ids := range w.records {
		require.Empty(w.t, ids, recordPath)
	}
	require.False(w.t, w.exists(namespaceGVR, "", uninstallTestNamespace), "the namespace is left")
	require.False(w.t, w.exists(
		networkPolicyGVR, uninstallTestPlane, ModuleDatabasePolicyName(uninstallTestNamespace, uninstallTestApi),
	), "the database policy is left")
	require.False(w.t, w.exists(secretGVR, uninstallTestPlane, ModuleInputsSecretName("example")), "the install config is left")
	require.False(w.t, w.exists(moduleConfigMapGVR, uninstallTestPlane, moduleUninstallName("example")), "the progress is left")

	// the control plane is untouched
	require.True(w.t, w.exists(namespaceGVR, "", uninstallTestPlane))
	require.Len(w.t, w.apis, 1)
}

// tablesJobs returns the Jobs created to drop the module's tables.
func (w *uninstallWorld) tablesJobs() []*unstructured.Unstructured {
	var jobs []*unstructured.Unstructured
	for _, action := range w.kube.Actions() {
		if create, ok := action.(k8stesting.CreateAction); ok && action.GetResource().Resource == "jobs" {
			jobs = append(jobs, create.GetObject().(*unstructured.Unstructured))
		}
	}

	return jobs
}

func TestUninstallRemovesEverythingTheModuleHas(t *testing.T) {
	w := newUninstallWorld(t)
	require.NoError(t, UninstallModule(w.uninstall()))
	w.requireRemoved()

	// creates were refused before the objects were checked for
	require.Equal(t, []bool{true}, w.listedWithFlag)

	// the hooks have what the module was installed with
	for _, calls := range [][]ModuleInstallContext{w.hooks.pre, w.hooks.post} {
		require.Len(t, calls, 1)
		require.Equal(t, uninstallTestNamespace, calls[0].ModuleNamespace)
		require.Equal(t, "registry.example", calls[0].ImageNamespace)
		require.Equal(t, "v1.2.3", calls[0].ImageTag)
		require.Equal(t, &uninstallTestConfig{Region: "stored"}, calls[0].InstallConfig)
	}
}

func TestUninstallDropsTheTablesWithTheInstalledMigrator(t *testing.T) {
	w := newUninstallWorld(t)
	require.NoError(t, UninstallModule(w.uninstall()))

	jobs := w.tablesJobs()
	require.Len(t, jobs, 1)
	job := jobs[0]
	require.Equal(t, uninstallTestNamespace, job.GetNamespace())
	pod, _, err := unstructured.NestedMap(job.Object, "spec", "template", "spec")
	require.NoError(t, err)
	containers := pod["containers"].([]interface{})
	require.Len(t, containers, 1)
	container := containers[0].(map[string]interface{})
	require.Equal(t, "registry.example/threeport-example-database-migrator:v1.2.3", container["image"])
	require.Equal(t, []interface{}{"/database-migrator"}, container["command"])
	require.Equal(t, []interface{}{"-env-file=/etc/threeport/env", "down-to", "0"}, container["args"])
	require.NotEmpty(t, pod["volumes"])
	require.NotEmpty(t, pod["imagePullSecrets"])
	require.NotContains(t, pod, "affinity")

	// the database admits the pod as the module's API server
	labels, _, err := unstructured.NestedStringMap(job.Object, "spec", "template", "metadata", "labels")
	require.NoError(t, err)
	require.Equal(t, map[string]string{
		LabelMaintenance:         "true",
		"app.kubernetes.io/name": uninstallTestApi,
	}, labels)
}

func TestUninstallKeepsTheTablesWhenAsked(t *testing.T) {
	w := newUninstallWorld(t)
	uninstall := w.uninstall()
	uninstall.KeepData = true
	require.NoError(t, UninstallModule(uninstall))
	require.Empty(t, w.tablesJobs())
	w.requireRemoved()
}

func TestUninstallOfAModuleThatIsNotInstalledSucceeds(t *testing.T) {
	w := newUninstallWorld(t)
	require.NoError(t, UninstallModule(w.uninstall()))
	changes := w.changes
	require.NoError(t, UninstallModule(w.uninstall()))
	require.Equal(t, changes, w.changes, "the second uninstall changed something")
}

func TestUninstallIsRefusedWhileObjectsExist(t *testing.T) {
	w := newUninstallWorld(t)
	w.widgets = []testWidget{
		{Common: api.Common{ID: util.Ptr(uint(3))}, Name: util.Ptr("blue")},
		{Common: api.Common{ID: util.Ptr(uint(4))}, DeletionScheduled: util.Ptr(time.Now())},
	}
	err := UninstallModule(w.uninstall())
	require.ErrorIs(t, err, ErrModuleHasObjects)
	require.ErrorContains(t, err, "v0.Widget: blue")
	require.ErrorContains(t, err, "v0.Widget: ID 4 (being deleted)")
	require.Empty(t, w.hooks.pre)
	w.requireUntouched()

	// once they are gone it goes through
	w.widgets = nil
	require.NoError(t, UninstallModule(w.uninstall()))
	w.requireRemoved()
}

// TestUninstallChecksTypesTheInstalledModuleAdded covers a plugin older than the
// module that is installed, whose migrator drops tables the plugin has no type
// for.
func TestUninstallChecksTypesTheInstalledModuleAdded(t *testing.T) {
	w := newUninstallWorld(t)
	w.register(7, "v0", "Widget", "widgets")
	w.register(7, "v0", "GadgetPolicy", "gadget-policies")
	w.register(7, "v1", "Widget", "widgets")
	// another module's, which has nothing to do with this one
	w.register(9, "v0", "Sprocket", "sprockets")
	w.served = map[string][]testWidget{
		"/module-7/v0/gadget-policies": {
			{Common: api.Common{ID: util.Ptr(uint(1240577758100553729))}},
			{Common: api.Common{ID: util.Ptr(uint(6))}, Name: util.Ptr("green"), DeletionScheduled: util.Ptr(time.Now())},
		},
		"/module-7/v1/widgets":   {{Common: api.Common{ID: util.Ptr(uint(8))}, Name: util.Ptr("red")}},
		"/module-9/v0/sprockets": {{Common: api.Common{ID: util.Ptr(uint(9))}, Name: util.Ptr("other")}},
	}

	err := UninstallModule(w.uninstall())
	require.ErrorIs(t, err, ErrModuleHasObjects)
	require.ErrorContains(t, err, "v0.GadgetPolicy: ID 1240577758100553729")
	require.ErrorContains(t, err, "v0.GadgetPolicy: green (being deleted)")
	require.ErrorContains(t, err, "v1.Widget: red")
	require.NotContains(t, err.Error(), "Sprocket")
	require.Empty(t, w.hooks.pre)
	w.requireUntouched()

	// once they are gone it goes through
	w.served["/module-7/v0/gadget-policies"], w.served["/module-7/v1/widgets"] = nil, nil
	require.NoError(t, UninstallModule(w.uninstall()))
	w.requireRemoved()
}

// TestUninstallPassesATypeTheInstalledModuleDropped covers a registration left by
// an earlier version of the module.  Nothing removes one, so it must not keep the
// module from ever being uninstalled.
func TestUninstallPassesATypeTheInstalledModuleDropped(t *testing.T) {
	w := newUninstallWorld(t)
	w.register(7, "v0", "Retired", "retireds")
	require.NoError(t, UninstallModule(w.uninstall()))
	w.requireRemoved()
}

// pluginType is a type the plugin has a generated client for, which gets a 404
// when the path isn't in served.
func pluginType(typeName, path string) ModuleObjectType {
	return ModuleObjects(typeName, func(apiClient *http.Client, apiEndpoint string) (*[]registeredObject, error) {
		return listRegisteredObjects(apiClient, apiEndpoint, path)
	})
}

// TestUninstallPassesAPluginTypeTheInstalledModuleLacks covers a plugin newer than
// the installed module, which has a type the module never registered, and one
// older, which has a type the module no longer serves.
func TestUninstallPassesAPluginTypeTheInstalledModuleLacks(t *testing.T) {
	for name, registered := range map[string]bool{"newer plugin": false, "older plugin": true} {
		t.Run(name, func(t *testing.T) {
			w := newUninstallWorld(t)
			w.register(7, "v0", "Widget", "widgets")
			if registered {
				w.register(7, "v0", "Gadget", "gadgets")
			}
			// another module's type of the same name doesn't count
			w.register(9, "v0", "Gadget", "gadgets")
			uninstall := func() ModuleUninstall {
				u := w.uninstall()
				u.Objects = append([]ModuleObjectType{pluginType("v0.Gadget", "/module-7/v0/gadgets")}, u.Objects...)

				return u
			}

			// the types the module does serve still count
			w.widgets = []testWidget{{Common: api.Common{ID: util.Ptr(uint(3))}, Name: util.Ptr("blue")}}
			err := UninstallModule(uninstall())
			require.ErrorIs(t, err, ErrModuleHasObjects)
			require.ErrorContains(t, err, "v0.Widget: blue")
			w.requireUntouched()

			w.widgets = nil
			require.NoError(t, UninstallModule(uninstall()))
			w.requireRemoved()
		})
	}
}

// TestUninstallIsRefusedWhenTheModuleDidNotAnswer covers an API server that hasn't
// loaded the route of a type yet, though another has created objects through it.
// It gives a 404 for that type and serves the module's others.
func TestUninstallIsRefusedWhenTheModuleDidNotAnswer(t *testing.T) {
	for name, known := range map[string]bool{"type the plugin has": true, "type it lacks": false} {
		t.Run(name, func(t *testing.T) {
			w := newUninstallWorld(t)
			gadgets := "/module-7/v0/gadgets"
			w.register(7, "v0", "Widget", "widgets")
			w.register(7, "v0", "Gadget", "gadgets")
			w.served = map[string][]testWidget{gadgets: {{Common: api.Common{ID: util.Ptr(uint(3))}, Name: util.Ptr("blue")}}}
			w.unrouted = map[string]bool{gadgets: true}
			uninstall := func() ModuleUninstall {
				u := w.uninstall()
				if known {
					u.Objects = append(u.Objects, pluginType("v0.Gadget", gadgets))
				}

				return u
			}
			err := UninstallModule(uninstall())
			require.ErrorContains(t, err, "v0.Gadget")
			require.ErrorContains(t, err, "has not loaded the module's routes")
			require.Empty(t, w.hooks.pre)
			w.requireUntouched()

			// once it has, the object is found
			w.unrouted = nil
			require.ErrorContains(t, UninstallModule(uninstall()), "v0.Gadget: blue")
			w.requireUntouched()
		})
	}
}

// TestUninstallIsRefusedWhenAnotherApiServerAnswers covers a list that gets a 404
// from an API server without the route, and a second request that one with it
// answers.
func TestUninstallIsRefusedWhenAnotherApiServerAnswers(t *testing.T) {
	w := newUninstallWorld(t)
	w.register(7, "v0", "Gadget", "gadgets")
	w.served = map[string][]testWidget{"/module-7/v0/gadgets": nil}
	uninstall := w.uninstall()
	uninstall.Objects = append(uninstall.Objects, pluginType("v0.Gadget", "/module-7/v0/elsewhere"))
	require.ErrorContains(t, UninstallModule(uninstall), "has not loaded the module's routes")
	w.requireUntouched()
}

// TestUninstallIsRefusedWhileAnOldPodOfTheModuleMayAnswer covers an upgrade that
// hasn't replaced every pod: an old one gives a 404 for a type the new version
// added.
func TestUninstallIsRefusedWhileAnOldPodOfTheModuleMayAnswer(t *testing.T) {
	for name, status := range map[string]map[string]interface{}{
		"not observed": {"observedGeneration": int64(1), "replicas": int64(2), "updatedReplicas": int64(2)},
		"old pod left": {"observedGeneration": int64(2), "replicas": int64(3), "updatedReplicas": int64(2)},
	} {
		t.Run(name, func(t *testing.T) {
			w := newUninstallWorld(t)
			w.register(7, "v0", "Gadget", "gadgets")
			setStatus := func(status map[string]interface{}) {
				deployments := w.kube.Resource(deploymentGVR).Namespace(uninstallTestNamespace)
				deployment, err := deployments.Get(context.Background(), uninstallTestApi, metav1.GetOptions{})
				require.NoError(t, err)
				deployment.SetGeneration(2)
				deployment.Object["status"] = status
				_, err = deployments.Update(context.Background(), deployment, metav1.UpdateOptions{})
				require.NoError(t, err)
			}
			setStatus(status)
			require.ErrorContains(t, UninstallModule(w.uninstall()), "upgrade of the module's API server has not finished")
			w.requireUntouched()

			setStatus(map[string]interface{}{"observedGeneration": int64(2), "replicas": int64(2), "updatedReplicas": int64(2)})
			require.NoError(t, UninstallModule(w.uninstall()))
			w.requireRemoved()
		})
	}
}

// TestUninstallIsRefusedWhenAPluginTypeHasNoRoute covers a type the module
// registered whose route is missing, so its objects can't be seen.
func TestUninstallIsRefusedWhenAPluginTypeHasNoRoute(t *testing.T) {
	w := newUninstallWorld(t)
	w.register(7, "v0", "Gadget", "")
	uninstall := w.uninstall()
	uninstall.Objects = append(uninstall.Objects, pluginType("v0.Gadget", "/module-7/v0/gadgets"))
	require.ErrorContains(t, UninstallModule(uninstall), "failed to check for objects of type v0.Gadget")
	w.requireUntouched()
}

// TestUninstallIsRefusedWhenATypeCannotBeChecked covers a registered type with no
// route to list it by.
func TestUninstallIsRefusedWhenATypeCannotBeChecked(t *testing.T) {
	w := newUninstallWorld(t)
	w.register(7, "v0", "Gadget", "")
	// a route of another module doesn't count
	w.register(9, "v0", "Gadget", "gadgets")
	err := UninstallModule(w.uninstall())
	require.ErrorContains(t, err, "v0.Gadget")
	require.ErrorContains(t, err, "the plugin of the version that is installed")
	w.requireUntouched()
}

func TestUninstallIsRefusedByThePreUninstallHook(t *testing.T) {
	w := newUninstallWorld(t)
	w.hooks.refuse = errors.New("a cluster still uses it")
	require.ErrorContains(t, UninstallModule(w.uninstall()), "a cluster still uses it")
	w.requireUntouched()
	require.Empty(t, w.hooks.post)
}

// TestUninstallIsRefusedWhenTheModuleClearsTheFlag covers a module API server
// that registers during the check, which writes back the registration it read.
func TestUninstallIsRefusedWhenTheModuleClearsTheFlag(t *testing.T) {
	for name, set := range map[string]func(w *uninstallWorld, clear func()){
		"while its objects are listed": func(w *uninstallWorld, clear func()) { w.onList = clear },
		"while the hook runs":          func(w *uninstallWorld, clear func()) { w.hooks.onPre = clear },
	} {
		t.Run(name, func(t *testing.T) {
			w := newUninstallWorld(t)
			set(w, func() { w.module().UninstallStarted = util.Ptr(false) })
			require.ErrorContains(t, UninstallModule(w.uninstall()), "registered again during the check")
			w.requireUntouched()
		})
	}
}

func TestUninstallIsRefusedByAControlPlaneThatPredatesIt(t *testing.T) {
	w := newUninstallWorld(t)
	w.oldApi = true
	require.ErrorContains(t, UninstallModule(w.uninstall()), "did not record that the uninstall started")
	w.requireUntouched()
}

func TestUninstallIsRefusedWhileAnInstallJobRuns(t *testing.T) {
	w := newUninstallWorld(t)
	job := moduleInstallJob(uninstallTestPlane, "example", w.module(), "", 1, "")
	require.NoError(t, w.kube.Tracker().Create(jobGVR, job, uninstallTestPlane))
	require.ErrorIs(t, UninstallModule(w.uninstall()), ErrModuleInstallRunning)
	require.Zero(t, w.changes)

	// a finished one goes with the module, or the next install would find it
	// and not run
	require.NoError(t, unstructured.SetNestedField(job.Object, int64(1), "status", "succeeded"))
	require.NoError(t, w.kube.Tracker().Update(jobGVR, job, uninstallTestPlane))
	require.NoError(t, UninstallModule(w.uninstall()))
	require.False(t, w.exists(jobGVR, uninstallTestPlane, job.GetName()))
}

func TestUninstallChecksTheNamespaceIsTheModules(t *testing.T) {
	setLabel := func(w *uninstallWorld, owner string) {
		namespace := testModuleNamespace(uninstallTestNamespace, "uid-1")
		namespace.SetLabels(map[string]string{ModuleNamespaceOwnerLabel: owner})
		require.NoError(w.t, w.kube.Tracker().Update(namespaceGVR, namespace, ""))
	}
	for name, test := range map[string]struct {
		change func(w *uninstallWorld)
		want   string
	}{
		"another module shares it": {
			change: func(w *uninstallWorld) {
				w.apis = append(w.apis, testModuleApiWithEndpoint(8, "module.example.io/other-module-api", "threeport-other-api-server", uninstallTestNamespace))
			},
			want: "holds module example and module other",
		},
		"it is the control plane's": {
			change: func(w *uninstallWorld) {
				w.module().Endpoint = util.Ptr(uninstallTestApi + "." + uninstallTestPlane + ".svc.cluster.local")
			},
			want: "in the control plane's namespace",
		},
		"another control plane owns it": {
			change: func(w *uninstallWorld) { setLabel(w, "other-plane") },
			want:   "was not installed by the control plane in primary-test",
		},
	} {
		t.Run(name, func(t *testing.T) {
			w := newUninstallWorld(t)
			test.change(w)
			require.ErrorContains(t, UninstallModule(w.uninstall()), test.want)
			require.Zero(t, w.changes, "the uninstall changed something before it was refused")
		})
	}

	// a blue-green upgrade leaves the label of the control plane it replaced
	t.Run("the label is stale but the deployment uses this database", func(t *testing.T) {
		w := newUninstallWorld(t)
		setLabel(w, "replaced-plane")
		deployment := uninstallTestDeployment(uninstallTestApi)
		require.NoError(t, unstructured.SetNestedSlice(deployment.Object, []interface{}{
			map[string]interface{}{"name": "api-server", "command": []interface{}{"--host " + controlPlaneDatabaseHost(uninstallTestPlane)}},
		}, "spec", "template", "spec", "containers"))
		require.NoError(t, w.kube.Tracker().Update(deploymentGVR, deployment, uninstallTestNamespace))
		require.NoError(t, UninstallModule(w.uninstall()))
		require.False(t, w.exists(namespaceGVR, "", uninstallTestNamespace))
	})

	// two control planes on one cluster, and the module is on the other one
	t.Run("another control plane's module with no registration here", func(t *testing.T) {
		w := newUninstallWorld(t)
		setLabel(w, "other-plane")
		w.apis = w.apis[:1]
		require.NoError(t, w.kube.Tracker().Delete(
			networkPolicyGVR, uninstallTestPlane, ModuleDatabasePolicyName(uninstallTestNamespace, uninstallTestApi),
		))
		require.NoError(t, UninstallModule(w.uninstall()))
		require.Zero(t, w.changes)
		require.True(t, w.exists(namespaceGVR, "", uninstallTestNamespace))
	})
}

// TestUninstallRemovesAnInstallThatNeverRegistered covers an install into a named
// namespace that failed before the module's API server registered it.
func TestUninstallRemovesAnInstallThatNeverRegistered(t *testing.T) {
	w := newUninstallWorld(t)
	w.apis = w.apis[:1]
	w.records = nil
	custom := testModuleNamespace("custom", "uid-2")
	custom.SetLabels(map[string]string{ModuleNamespaceOwnerLabel: uninstallTestPlane})
	require.NoError(t, w.kube.Tracker().Add(custom))
	require.NoError(t, w.kube.Tracker().Add(ModuleDatabasePolicy(
		uninstallTestPlane, custom, uninstallTestApi, map[string]string{"app.kubernetes.io/name": uninstallTestApi},
	)))
	require.NoError(t, w.kube.Tracker().Delete(
		networkPolicyGVR, uninstallTestPlane, ModuleDatabasePolicyName(uninstallTestNamespace, uninstallTestApi),
	))

	require.NoError(t, UninstallModule(w.uninstall()))
	require.False(t, w.exists(namespaceGVR, "", "custom"))
	require.True(t, w.exists(namespaceGVR, "", uninstallTestNamespace))
	require.Empty(t, w.tablesJobs())
	require.Len(t, w.hooks.post, 1)
}

// TestUninstallFinishesAfterAnInterruptionAtAnyChange stops an uninstall at each
// change it makes, once with that change alone failing and once with everything
// after it failing too, as when the command is killed.  Running it again has to
// finish the job, whatever was done.
func TestUninstallFinishesAfterAnInterruptionAtAnyChange(t *testing.T) {
	whole := newUninstallWorld(t)
	require.NoError(t, UninstallModule(whole.uninstall()))
	require.Greater(t, whole.changes, 15)

	for _, down := range []bool{false, true} {
		for failAt := 1; failAt <= whole.changes; failAt++ {
			t.Run(fmt.Sprintf("change %d, killed %t", failAt, down), func(t *testing.T) {
				w := newUninstallWorld(t)
				w.failAt, w.down = failAt, down
				err := UninstallModule(w.uninstall())
				require.Error(t, err)
				w.broken = false

				// while the uninstall is unfinished an install is refused, and
				// a module that was not refused stays stopped
				unfinished := w.exists(moduleConfigMapGVR, uninstallTestPlane, moduleUninstallName("example"))
				uninstall := w.uninstall()
				rejected := RejectUninstallingModule(
					w.kube, uninstall.Context.ApiClient, uninstall.Context.ApiEndpoint, uninstallTestPlane, "example", uninstallTestName,
				)
				if unfinished {
					require.ErrorIs(t, rejected, ErrModuleUninstalling)
				} else {
					require.NoError(t, rejected)
					w.requireUntouched()
				}

				require.NoError(t, UninstallModule(w.uninstall()))
				w.requireRemoved()
				require.NotEmpty(t, w.hooks.post)

				// every call has what the module was installed with, whether or
				// not its registration was still there
				for _, call := range append(w.hooks.pre, w.hooks.post...) {
					require.Equal(t, uninstallTestNamespace, call.ModuleNamespace)
					require.Equal(t, "registry.example", call.ImageNamespace)
					require.Equal(t, "v1.2.3", call.ImageTag)
					require.Equal(t, &uninstallTestConfig{Region: "stored"}, call.InstallConfig)
				}
				require.NoError(t, RejectUninstallingModule(
					w.kube, uninstall.Context.ApiClient, uninstall.Context.ApiEndpoint, uninstallTestPlane, "example", uninstallTestName,
				))
			})
		}
	}
}

// TestUninstallKeepsItsChoiceAboutTheTables covers a rerun that asks for the
// other thing once the tables are dealt with.
func TestUninstallKeepsItsChoiceAboutTheTables(t *testing.T) {
	for _, keep := range []bool{false, true} {
		t.Run(fmt.Sprintf("keep %t", keep), func(t *testing.T) {
			w := newUninstallWorld(t)
			w.kube.PrependReactor("delete", "namespaces", func(k8stesting.Action) (bool, runtime.Object, error) {
				if w.failAt == -1 {
					return false, nil, nil
				}

				return true, nil, errInterrupted
			})
			uninstall := w.uninstall()
			uninstall.KeepData = keep
			require.ErrorIs(t, UninstallModule(uninstall), errInterrupted)
			w.failAt = -1

			changes := w.changes
			uninstall.KeepData = !keep
			require.ErrorContains(t, UninstallModule(uninstall), "--keep-data to finish")
			require.Equal(t, changes, w.changes)

			uninstall.KeepData = keep
			require.NoError(t, UninstallModule(uninstall))
			w.requireRemoved()
		})
	}
}

// TestUninstallIsRefusedWhileAnotherRuns covers a second command that is run while
// the first is going, before and after it has started to remove the module.
func TestUninstallIsRefusedWhileAnotherRuns(t *testing.T) {
	for name, set := range map[string]func(w *uninstallWorld, second func()){
		"while it checks":  func(w *uninstallWorld, second func()) { w.hooks.onPre = second },
		"while it removes": func(w *uninstallWorld, second func()) { w.hooks.onPost = second },
	} {
		t.Run(name, func(t *testing.T) {
			w := newUninstallWorld(t)
			setForTest(t, &uninstallHoldRenewal, time.Millisecond)
			setForTest(t, &uninstallHoldTimeout, 10*time.Second)
			ran := 0
			set(w, func() {
				ran++
				before, err := readModuleUninstall(w.kube, uninstallTestPlane, "example")
				require.NoError(t, err)
				err = UninstallModule(w.uninstall())
				require.ErrorIs(t, err, ErrModuleUninstalling)
				require.ErrorContains(t, err, "another uninstall of module example is running")

				// what protects the first is as it was
				after, err := readModuleUninstall(w.kube, uninstallTestPlane, "example")
				require.NoError(t, err)
				delete(before, uninstallRenewedKey)
				delete(after, uninstallRenewedKey)
				require.Equal(t, before, after)
				if module := w.module(); module != nil {
					require.True(t, boolSet(module.UninstallStarted))
				}
			})
			require.NoError(t, UninstallModule(w.uninstall()))
			require.Equal(t, 1, ran, "the second command ran a hook")
			w.requireRemoved()
		})
	}
}

// TestAnUninstallThatWasTakenOverUndoesNothing covers a run that stalls during its
// checks for so long that another takes over and starts to remove the module.
// When it goes on, its checks fail, and it must leave the flag and the progress
// that keep the module stopped.
func TestAnUninstallThatWasTakenOverUndoesNothing(t *testing.T) {
	w := newUninstallWorld(t)
	w.tablesFail = true
	w.hooks.onPre = func() {
		w.hooks.onPre = nil
		require.ErrorContains(t, UninstallModule(w.uninstall()), "failed to drop the tables")
		w.hooks.refuse = errors.New("the module does not answer")
	}
	err := UninstallModule(w.uninstall())
	require.ErrorContains(t, err, "the module does not answer")
	require.ErrorContains(t, err, "another uninstall of module example took over")

	require.True(t, boolSet(w.module().UninstallStarted), "the flag was cleared")
	progress, err := readModuleUninstall(w.kube, uninstallTestPlane, "example")
	require.NoError(t, err)
	require.Equal(t, uninstallDone, progress[uninstallCheckedKey])
	require.Zero(t, w.replicas(uninstallTestApi))

	// neither run is left holding it
	w.tablesFail, w.hooks.refuse = false, nil
	setForTest(t, &uninstallHoldTimeout, time.Hour)
	require.NoError(t, UninstallModule(w.uninstall()))
	w.requireRemoved()
}

// TestAnUninstallThatWasTakenOverStops covers a run that passed its checks and
// stalls before it removes anything more.
func TestAnUninstallThatWasTakenOverStops(t *testing.T) {
	w := newUninstallWorld(t)
	run, err := prepareModuleUninstall(w.uninstall())
	require.NoError(t, err)
	require.NoError(t, run.start())
	require.NoError(t, run.check())

	keep := w.uninstall()
	keep.KeepData = true
	require.NoError(t, UninstallModule(keep))
	require.ErrorIs(t, run.record(uninstallTablesKey, uninstallTablesDropping), ErrModuleUninstalling)
	require.ErrorIs(t, run.hold.remove(), ErrModuleUninstalling)
	run.release()
	require.False(t, w.exists(moduleConfigMapGVR, uninstallTestPlane, moduleUninstallName("example")))
}

// TestUninstallStopsDroppingTablesItIsToKeep covers a rerun that asks to keep the
// tables while the Job of the run before it is still dropping them.
func TestUninstallStopsDroppingTablesItIsToKeep(t *testing.T) {
	w := newUninstallWorld(t)
	w.tablesRun = true
	uninstall := w.uninstall()
	require.ErrorContains(t, UninstallModule(uninstall), "has not finished")
	job := moduleUninstallName("example")
	require.True(t, w.exists(jobGVR, uninstallTestNamespace, job))

	// a Job that can't be stopped goes on dropping tables, so they aren't kept
	refuse := true
	w.kube.PrependReactor("delete", "jobs", func(k8stesting.Action) (bool, runtime.Object, error) {
		return refuse, nil, errInterrupted
	})
	uninstall.KeepData = true
	require.ErrorIs(t, UninstallModule(uninstall), errInterrupted)
	progress, err := readModuleUninstall(w.kube, uninstallTestPlane, "example")
	require.NoError(t, err)
	require.Equal(t, uninstallTablesDropping, progress[uninstallTablesKey])

	// it is stopped before anything else of the module changes
	refuse = false
	w.kube.ClearActions()
	require.NoError(t, UninstallModule(uninstall))
	for _, action := range w.kube.Actions() {
		if verb := action.GetVerb(); verb != "get" && verb != "list" && action.GetResource() != moduleConfigMapGVR {
			require.Equal(t, "delete jobs", verb+" "+action.GetResource().Resource)

			break
		}
	}
	require.Empty(t, w.tablesJobs(), "the rerun started the Job again")
	w.requireRemoved()
}

func TestUninstallReportsTablesItCouldNotDrop(t *testing.T) {
	w := newUninstallWorld(t)
	w.tablesFail = true
	err := UninstallModule(w.uninstall())
	require.ErrorContains(t, err, "kubectl logs -n threeport-example job/threeport-example-uninstall")
	require.True(t, w.exists(namespaceGVR, "", uninstallTestNamespace), "the logs are gone")
	require.NotNil(t, w.module())

	// a rerun replaces the failed Job
	w.tablesFail = false
	require.NoError(t, UninstallModule(w.uninstall()))
	require.Len(t, w.tablesJobs(), 2)
	w.requireRemoved()
}

// TestUninstallLeavesANamespaceCreatedSince covers a rerun after the module's
// namespace was deleted and another was created with its name.
func TestUninstallLeavesANamespaceCreatedSince(t *testing.T) {
	w := newUninstallWorld(t)
	uninstall := w.uninstall()
	w.kube.PrependReactor("delete", "networkpolicies", func(k8stesting.Action) (bool, runtime.Object, error) {
		if w.failAt == -1 {
			return false, nil, nil
		}

		return true, nil, errInterrupted
	})
	require.ErrorIs(t, UninstallModule(uninstall), errInterrupted)
	w.failAt = -1
	require.NoError(t, w.kube.Tracker().Add(testModuleNamespace(uninstallTestNamespace, "uid-new")))

	require.NoError(t, UninstallModule(uninstall))
	require.True(t, w.exists(namespaceGVR, "", uninstallTestNamespace))
	require.Nil(t, w.module())
}

// TestAnUninstallingModuleIsNotStartedAgain covers what the control plane's
// lifecycle code does with a module whose uninstall was interrupted after it was
// stopped.
func TestAnUninstallingModuleIsNotStartedAgain(t *testing.T) {
	w := newUninstallWorld(t)
	w.tablesFail = true
	require.Error(t, UninstallModule(w.uninstall()))
	require.Zero(t, w.replicas(uninstallTestApi))
	apiClient, apiEndpoint := w.serve()
	mapper := WorkloadRESTMapper()
	cpi := NewInstaller(Namespace(uninstallTestPlane))
	instance := &api.ControlPlaneInstance{Namespace: util.Ptr(uninstallTestPlane)}
	before := w.changes

	// the reconcile, whether or not the deployment is still there
	require.NoError(t, ReconcileInstalledModuleImages(w.kube, &mapper, apiClient, apiEndpoint, instance, cpi))
	require.NoError(t, w.kube.Tracker().Delete(deploymentGVR, uninstallTestNamespace, uninstallTestApi))
	require.NoError(t, ReconcileInstalledModuleImages(w.kube, &mapper, apiClient, apiEndpoint, instance, cpi))

	// a blue-green upgrade
	require.NoError(t, cpi.redeployInstalledModule(w.kube, mapper, *w.module(), nil, time.Time{}))

	// a reinstall or a restore, which scale down what they find
	deployments, err := cpi.DiscoverModuleDeployments(apiClient, apiEndpoint)
	require.NoError(t, err)
	require.Empty(t, deployments)
	servers, err := cpi.DiscoverModuleApiServers(apiClient, apiEndpoint)
	require.NoError(t, err)
	require.Empty(t, servers)

	// and start again what they scaled down, which a backup from before the
	// uninstall may have recorded
	scales := []ModuleDeploymentScale{{Namespace: uninstallTestNamespace, Name: uninstallTestCtl, Replicas: 2}}
	require.NoError(t, cpi.RestoreModuleScale(w.kube, scales))
	require.NoError(t, cpi.resumeModuleWriters(w.kube, scales))

	// an install job, for a request or a repair
	finished, err := EnsureModuleInstallJob(w.kube, &mapper, instance, cpi, w.module(), "")
	require.NoError(t, err)
	require.False(t, finished)

	require.Equal(t, before, w.changes, "the control plane changed something of the module")
	require.Zero(t, w.replicas(uninstallTestCtl))
}

// TestARefusedUninstallDoesNotKeepAModuleStopped covers a restore that runs before
// an uninstall's checks pass: the module has to run for the checks.
func TestARefusedUninstallDoesNotKeepAModuleStopped(t *testing.T) {
	w := newUninstallWorld(t)
	run, err := prepareModuleUninstall(w.uninstall())
	require.NoError(t, err)
	require.NoError(t, run.start())
	scales := []ModuleDeploymentScale{
		{Namespace: uninstallTestNamespace, Name: uninstallTestCtl, Replicas: 2},
		{Namespace: "elsewhere", Name: "other", Replicas: 1},
	}
	kept, err := withoutUninstallingModules(w.kube, uninstallTestPlane, scales)
	require.NoError(t, err)
	require.Equal(t, scales, kept)

	require.NoError(t, run.check())
	kept, err = withoutUninstallingModules(w.kube, uninstallTestPlane, scales)
	require.NoError(t, err)
	require.Equal(t, scales[1:], kept)
}

// TestABlueGreenUpgradeCarriesAnUninstall covers an uninstall that is finished on
// the control plane that replaced the one it started on.
func TestABlueGreenUpgradeCarriesAnUninstall(t *testing.T) {
	w := newUninstallWorld(t)
	w.tablesFail = true
	require.Error(t, UninstallModule(w.uninstall()))
	w.tablesFail = false

	require.NoError(t, CopyModuleUninstalls(w.kube, uninstallTestPlane, "replacement"))
	require.NoError(t, CopyModuleUninstalls(w.kube, uninstallTestPlane, "replacement"), "copying again")
	for _, name := range append(ModuleCopiedSecretNames(), ModuleInputsSecretName("example")) {
		mapper := uninstallTestMapper()
		require.NoError(t, CopySecret(w.kube, mapper, name, uninstallTestPlane, "replacement"))
	}

	uninstall := w.uninstall()
	uninstall.Context.ControlPlaneNamespace = "replacement"
	require.NoError(t, UninstallModule(uninstall))
	require.Nil(t, w.module())
	require.False(t, w.exists(namespaceGVR, "", uninstallTestNamespace))
	require.False(t, w.exists(moduleConfigMapGVR, "replacement", moduleUninstallName("example")))
}

// TestAnInstallRequestWaitsForAnUninstall covers a request whose install job
// failed: the job is neither replaced nor counted while the uninstall runs, and a
// job that already installed the module still ends its request.
func TestAnInstallRequestWaitsForAnUninstall(t *testing.T) {
	w := newUninstallWorld(t)
	run, err := prepareModuleUninstall(w.uninstall())
	require.NoError(t, err)
	require.NoError(t, run.start())
	mapper := WorkloadRESTMapper()
	cpi := NewInstaller(Namespace(uninstallTestPlane))
	instance := &api.ControlPlaneInstance{Namespace: util.Ptr(uninstallTestPlane)}
	job := moduleInstallJob(uninstallTestPlane, "example", w.module(), "", 1, "")
	require.NoError(t, unstructured.SetNestedSlice(job.Object, []interface{}{
		map[string]interface{}{"type": "Failed", "status": "True"},
	}, "status", "conditions"))
	require.NoError(t, w.kube.Tracker().Create(jobGVR, job, uninstallTestPlane))
	before := w.changes

	finished, err := EnsureModuleInstallJob(w.kube, &mapper, instance, cpi, w.module(), "")
	require.NoError(t, err)
	require.False(t, finished)
	require.Equal(t, before, w.changes)

	unstructured.RemoveNestedField(job.Object, "status")
	require.NoError(t, unstructured.SetNestedField(job.Object, int64(1), "status", "succeeded"))
	require.NoError(t, w.kube.Tracker().Update(jobGVR, job, uninstallTestPlane))
	finished, err = EnsureModuleInstallJob(w.kube, &mapper, instance, cpi, w.module(), "")
	require.NoError(t, err)
	require.True(t, finished)
}

// TestUninstallIgnoresTheTablesPodWhenItWaits covers a rerun that finds the pod of
// an earlier run's Job, which has the API server's labels and stays after it ends.
func TestUninstallIgnoresTheTablesPodWhenItWaits(t *testing.T) {
	w := newUninstallWorld(t)
	setForTest(t, &restoreWritersWait, 5*time.Millisecond)
	pod := func(name string, labels map[string]string) *unstructured.Unstructured {
		object := &unstructured.Unstructured{}
		object.SetAPIVersion("v1")
		object.SetKind("Pod")
		object.SetName(name)
		object.SetNamespace(uninstallTestNamespace)
		labels["app.kubernetes.io/name"] = uninstallTestApi
		object.SetLabels(labels)

		return object
	}
	require.NoError(t, w.kube.Tracker().Add(pod("tables", map[string]string{jobNameLabel: "threeport-example-uninstall"})))
	require.NoError(t, w.kube.Tracker().Add(pod("server", map[string]string{})))
	require.ErrorContains(t, UninstallModule(w.uninstall()), "pods still running after the scale-down: server")

	require.NoError(t, w.kube.Resource(podResource).Namespace(uninstallTestNamespace).Delete(
		context.Background(), "server", metav1.DeleteOptions{},
	))
	require.NoError(t, UninstallModule(w.uninstall()))
	w.requireRemoved()
}
