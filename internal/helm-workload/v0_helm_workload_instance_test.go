package helmworkload

import (
	"context"
	"encoding/json"
	"errors"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
	"time"

	"github.com/go-logr/logr"
	"github.com/stretchr/testify/require"
	"gorm.io/datatypes"
	kubeerr "k8s.io/apimachinery/pkg/api/errors"
	"k8s.io/apimachinery/pkg/api/meta"
	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"
	"k8s.io/apimachinery/pkg/apis/meta/v1/unstructured"
	"k8s.io/apimachinery/pkg/runtime"
	"k8s.io/apimachinery/pkg/runtime/schema"
	fakedynamic "k8s.io/client-go/dynamic/fake"
	kubetesting "k8s.io/client-go/testing"

	"github.com/threeport/threeport/internal/agent"
	workload_util "github.com/threeport/threeport/internal/kubernetes-workload/util"
	apiserver_lib "github.com/threeport/threeport/pkg/api-server/lib/v0"
	api "github.com/threeport/threeport/pkg/api/v0"
	controller "github.com/threeport/threeport/pkg/controller/v0"
	util "github.com/threeport/threeport/pkg/util/v0"
)

const (
	releaseNamespaceName = "gateway-system"

	// releaseNamespaceManifest is the release namespace as a kubernetes
	// workload stores it
	releaseNamespaceManifest = `{"apiVersion":"v1","kind":"Namespace","metadata":{"name":"gateway-system"}}`
)

// namespacesResource is the kubernetes resource that holds namespaces.
var namespacesResource = schema.GroupVersionResource{Version: "v1", Resource: "namespaces"}

// fakeReconciler returns a reconciler whose Threeport API answers a get of
// each path with the objects given, and any other request with 404.
func fakeReconciler(t *testing.T, objects map[string][]apiserver_lib.Object) *controller.Reconciler {
	t.Helper()

	// serve the objects by path
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		found, served := objects[r.URL.Path]
		status := http.StatusOK
		if !served || r.Method != http.MethodGet {
			status = http.StatusNotFound
		}
		w.Header().Set("Content-Type", "application/json")
		w.WriteHeader(status)
		_ = json.NewEncoder(w).Encode(apiserver_lib.Response{
			Status: apiserver_lib.Status{Code: status},
			Data:   found,
		})
	}))
	t.Cleanup(server.Close)

	return &controller.Reconciler{
		APIClient: &http.Client{},
		APIServer: strings.TrimPrefix(server.URL, "http://"),
	}
}

// fakeNamespaceCluster returns a cluster that holds the release namespace.
func fakeNamespaceCluster(t *testing.T) (*fakedynamic.FakeDynamicClient, *meta.RESTMapper) {
	t.Helper()

	// map the namespace kind
	mapper := meta.NewDefaultRESTMapper([]schema.GroupVersion{{Version: "v1"}})
	mapper.Add(schema.GroupVersionKind{Version: "v1", Kind: "Namespace"}, meta.RESTScopeRoot)
	var restMapper meta.RESTMapper = mapper

	// store the namespace
	namespace := &unstructured.Unstructured{}
	require.NoError(t, namespace.UnmarshalJSON([]byte(releaseNamespaceManifest)))

	return fakedynamic.NewSimpleDynamicClient(runtime.NewScheme(), namespace), &restMapper
}

// testHelmWorkloadInstance returns an instance in the release namespace.
func testHelmWorkloadInstance(id uint) *api.HelmWorkloadInstance {
	return &api.HelmWorkloadInstance{
		Common:                      api.Common{ID: util.Ptr(id)},
		Instance:                    api.Instance{Name: util.Ptr("chart")},
		KubernetesRuntimeInstanceID: util.Ptr(uint(1)),
		ReleaseNamespace:            util.Ptr(releaseNamespaceName),
	}
}

// TestDeleteUnusedNamespace covers which workloads keep the release namespace
// of a helm workload that is deleted.
func TestDeleteUnusedNamespace(t *testing.T) {
	uninstalling := testHelmWorkloadInstance(8)
	uninstalling.DeletionScheduled = util.Ptr(time.Now())
	uninstalled := testHelmWorkloadInstance(8)
	uninstalled.DeletionScheduled = util.Ptr(time.Now())
	uninstalled.DeletionAcknowledged = util.Ptr(time.Now())
	kubernetesWorkloadInstance := api.KubernetesWorkloadInstance{
		Common:                         api.Common{ID: util.Ptr(uint(3))},
		KubernetesRuntimeInstanceID:    util.Ptr(uint(1)),
		KubernetesWorkloadDefinitionID: util.Ptr(uint(4)),
	}

	tests := []struct {
		name                        string
		helmWorkloadInstances       []apiserver_lib.Object
		kubernetesWorkloadInstances []apiserver_lib.Object
		kept                        bool
	}{
		{name: "no other workload"},
		{
			name:                  "another helm workload",
			helmWorkloadInstances: []apiserver_lib.Object{*testHelmWorkloadInstance(8)},
			kept:                  true,
		},
		{
			name:                  "another helm workload that is not uninstalled yet",
			helmWorkloadInstances: []apiserver_lib.Object{*uninstalling},
			kept:                  true,
		},
		{
			name:                  "another helm workload that is uninstalled",
			helmWorkloadInstances: []apiserver_lib.Object{*uninstalled},
		},
		{
			name:                        "a kubernetes workload that deployed the namespace",
			kubernetesWorkloadInstances: []apiserver_lib.Object{kubernetesWorkloadInstance},
			kept:                        true,
		},
	}

	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			// serve the deleted instance beside the other workload
			helmWorkloadInstance := testHelmWorkloadInstance(7)
			reconciler := fakeReconciler(t, map[string][]apiserver_lib.Object{
				api.PathHelmWorkloadInstances:       append(tt.helmWorkloadInstances, *helmWorkloadInstance),
				api.PathKubernetesWorkloadInstances: tt.kubernetesWorkloadInstances,
				api.PathKubernetesWorkloadResourceInstances: {api.KubernetesWorkloadResourceInstance{
					JSONDefinition: util.Ptr(datatypes.JSON(releaseNamespaceManifest)),
				}},
			})
			kubeClient, mapper := fakeNamespaceCluster(t)

			// delete the namespace if nothing else uses it
			log := logr.Discard()
			require.NoError(t, deleteUnusedNamespace(
				reconciler, helmWorkloadInstance, releaseNamespaceName, kubeClient, mapper, &log,
			))
			_, err := kubeClient.
				Resource(namespacesResource).
				Get(context.Background(), releaseNamespaceName, metav1.GetOptions{})
			if tt.kept {
				require.NoError(t, err)
				return
			}
			require.True(t, kubeerr.IsNotFound(err))
		})
	}
}

// TestAcknowledgeUninstall covers how an uninstall is recorded in the Threeport
// API for the workloads that share the namespace.
func TestAcknowledgeUninstall(t *testing.T) {
	// keep each update the Threeport API gets
	var updates []api.HelmWorkloadInstance
	status := http.StatusOK
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		var update api.HelmWorkloadInstance
		_ = json.NewDecoder(r.Body).Decode(&update)
		updates = append(updates, update)
		w.Header().Set("Content-Type", "application/json")
		w.WriteHeader(status)
		_ = json.NewEncoder(w).Encode(apiserver_lib.Response{
			Status: apiserver_lib.Status{Code: status},
			Data:   []apiserver_lib.Object{update},
		})
	}))
	t.Cleanup(server.Close)
	reconciler := &controller.Reconciler{
		APIClient: &http.Client{},
		APIServer: strings.TrimPrefix(server.URL, "http://"),
	}

	// the update carries the acknowledgement and does not confirm the deletion
	helmWorkloadInstance := testHelmWorkloadInstance(7)
	require.NoError(t, acknowledgeUninstall(reconciler, helmWorkloadInstance))
	require.Len(t, updates, 1)
	require.NotNil(t, updates[0].DeletionAcknowledged)
	require.Nil(t, updates[0].DeletionConfirmed)

	// a failed update is returned, so the deletion is tried again
	status = http.StatusInternalServerError
	require.ErrorContains(t, acknowledgeUninstall(reconciler, helmWorkloadInstance), "failed to acknowledge uninstall")

	// a retry after it was recorded sends nothing
	updates = nil
	helmWorkloadInstance.DeletionAcknowledged = util.Ptr(time.Now())
	require.NoError(t, acknowledgeUninstall(reconciler, helmWorkloadInstance))
	require.Empty(t, updates)
}

// TestDeleteUnusedNamespace_ReportsAFailedDelete covers a cluster that refuses
// to delete the namespace.
func TestDeleteUnusedNamespace_ReportsAFailedDelete(t *testing.T) {
	// refuse the delete
	reconciler := fakeReconciler(t, map[string][]apiserver_lib.Object{
		api.PathHelmWorkloadInstances:       nil,
		api.PathKubernetesWorkloadInstances: nil,
	})
	kubeClient, mapper := fakeNamespaceCluster(t)
	kubeClient.PrependReactor("delete", "namespaces", func(kubetesting.Action) (bool, runtime.Object, error) {
		return true, nil, errors.New("delete refused")
	})

	// the reconciler hears of it, so the delete is tried again
	log := logr.Discard()
	err := deleteUnusedNamespace(
		reconciler, testHelmWorkloadInstance(7), releaseNamespaceName, kubeClient, mapper, &log,
	)
	require.ErrorContains(t, err, "delete refused")
}

// TestDeleteChartNamespaces covers which namespaces are deleted with a helm
// workload, and that a retry deletes one an earlier attempt could not.
func TestDeleteChartNamespaces(t *testing.T) {
	// chartNamespaceObject returns a namespace as helm deploys it
	chartNamespaceObject := func(name, instanceID, releaseName string) *unstructured.Unstructured {
		namespace := &unstructured.Unstructured{}
		namespace.SetAPIVersion("v1")
		namespace.SetKind("Namespace")
		namespace.SetName(name)
		namespace.SetLabels(map[string]string{agent.HelmWorkloadInstanceLabelKey: instanceID})
		namespace.SetAnnotations(map[string]string{helmReleaseNameAnnotation: releaseName})
		return namespace
	}

	// store the chart's namespace beside ones that are not its own
	reconciler := fakeReconciler(t, map[string][]apiserver_lib.Object{
		api.PathHelmWorkloadInstances:       nil,
		api.PathKubernetesWorkloadInstances: nil,
	})
	kubeClient, mapper := fakeNamespaceCluster(t)
	for _, namespace := range []*unstructured.Unstructured{
		chartNamespaceObject("extra", "7", "chart-release"),
		chartNamespaceObject("another-instance", "8", "chart-release"),
		chartNamespaceObject("another-control-plane", "7", "other-release"),
	} {
		require.NoError(t, kubeClient.Tracker().Add(namespace))
	}

	// refuse the first delete
	refused := false
	kubeClient.PrependReactor("delete", "namespaces", func(kubetesting.Action) (bool, runtime.Object, error) {
		if refused {
			return false, nil, nil
		}
		refused = true
		return true, nil, errors.New("delete refused")
	})

	// the first attempt reports the failure and the retry succeeds
	log := logr.Discard()
	deleteNamespaces := func() error {
		return deleteChartNamespaces(reconciler, testHelmWorkloadInstance(7), kubeClient, mapper, &log)
	}
	require.ErrorContains(t, deleteNamespaces(), "delete refused")
	require.NoError(t, deleteNamespaces())

	// only the chart's namespace is gone
	remaining, err := kubeClient.
		Resource(namespacesResource).
		List(context.Background(), metav1.ListOptions{})
	require.NoError(t, err)
	var names []string
	for _, namespace := range remaining.Items {
		names = append(names, namespace.GetName())
	}
	require.ElementsMatch(t, []string{releaseNamespaceName, "another-instance", "another-control-plane"}, names)
}

// namespaceOwnerReconciler returns a reconciler whose Threeport API holds a
// namespace owner with the resources given.
func namespaceOwnerReconciler(
	t *testing.T,
	reconciled bool,
	resourceInstances ...apiserver_lib.Object,
) *controller.Reconciler {
	t.Helper()

	return fakeReconciler(t, map[string][]apiserver_lib.Object{
		api.PathKubernetesWorkloadInstances + "/3": {api.KubernetesWorkloadInstance{
			Common:         api.Common{ID: util.Ptr(uint(3))},
			Instance:       api.Instance{Name: util.Ptr("owner")},
			Reconciliation: api.Reconciliation{Reconciled: &reconciled},
		}},
		api.PathKubernetesWorkloadResourceInstances: resourceInstances,
	})
}

// deployedNamespace returns the namespace as its owner's resource instance.
func deployedNamespace() api.KubernetesWorkloadResourceInstance {
	return api.KubernetesWorkloadResourceInstance{
		JSONDefinition: util.Ptr(datatypes.JSON(releaseNamespaceManifest)),
	}
}

// joinedHelmWorkloadInstance returns an instance that shares the namespace of
// a kubernetes workload instance and has not been installed.
func joinedHelmWorkloadInstance() *api.HelmWorkloadInstance {
	helmWorkloadInstance := testHelmWorkloadInstance(7)
	helmWorkloadInstance.ReleaseNamespace = nil
	helmWorkloadInstance.NamespaceKubernetesWorkloadInstanceID = util.Ptr(uint(3))

	return helmWorkloadInstance
}

// TestSetReleaseNamespace covers where a chart is installed.
func TestSetReleaseNamespace(t *testing.T) {
	t.Run("a namespace the user chose is kept", func(t *testing.T) {
		helmWorkloadInstance := testHelmWorkloadInstance(7)
		require.NoError(t, setReleaseNamespace(fakeReconciler(t, nil), helmWorkloadInstance))
		require.Equal(t, releaseNamespaceName, *helmWorkloadInstance.ReleaseNamespace)
	})

	t.Run("a namespace is generated when none is chosen", func(t *testing.T) {
		helmWorkloadInstance := testHelmWorkloadInstance(7)
		helmWorkloadInstance.ReleaseNamespace = nil
		require.NoError(t, setReleaseNamespace(fakeReconciler(t, nil), helmWorkloadInstance))
		require.True(t, strings.HasPrefix(*helmWorkloadInstance.ReleaseNamespace, "chart-"))
	})

	t.Run("the namespace of the owner is used", func(t *testing.T) {
		helmWorkloadInstance := joinedHelmWorkloadInstance()
		reconciler := namespaceOwnerReconciler(t, true, deployedNamespace())
		require.NoError(t, setReleaseNamespace(reconciler, helmWorkloadInstance))
		require.Equal(t, releaseNamespaceName, *helmWorkloadInstance.ReleaseNamespace)
	})

	t.Run("an owner that has not deployed is waited for", func(t *testing.T) {
		helmWorkloadInstance := joinedHelmWorkloadInstance()
		err := setReleaseNamespace(namespaceOwnerReconciler(t, false), helmWorkloadInstance)
		require.ErrorIs(t, err, workload_util.ErrNamespaceOwnerNotReady)
		require.Nil(t, helmWorkloadInstance.ReleaseNamespace)
	})
}

// TestInstalledReleaseNamespace covers where an uninstall looks for a release.
func TestInstalledReleaseNamespace(t *testing.T) {
	tests := []struct {
		name                 string
		reconciler           *controller.Reconciler
		helmWorkloadInstance *api.HelmWorkloadInstance
		expected             string
	}{
		{
			name:                 "the namespace recorded at install",
			reconciler:           fakeReconciler(t, nil),
			helmWorkloadInstance: testHelmWorkloadInstance(7),
			expected:             releaseNamespaceName,
		},
		{
			name:                 "the namespace of the owner when none was recorded",
			reconciler:           namespaceOwnerReconciler(t, true, deployedNamespace()),
			helmWorkloadInstance: joinedHelmWorkloadInstance(),
			expected:             releaseNamespaceName,
		},
		{
			name:                 "none when the owner has not deployed",
			reconciler:           namespaceOwnerReconciler(t, false),
			helmWorkloadInstance: joinedHelmWorkloadInstance(),
		},
		{
			name:                 "none when the owner has no namespace",
			reconciler:           namespaceOwnerReconciler(t, true),
			helmWorkloadInstance: joinedHelmWorkloadInstance(),
		},
	}

	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			// look the namespace up
			namespace, err := workload_util.InstalledReleaseNamespace(tt.reconciler, tt.helmWorkloadInstance)
			require.NoError(t, err)
			require.Equal(t, tt.expected, namespace)
		})
	}
}
