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
	uninstalled := testHelmWorkloadInstance(8)
	uninstalled.DeletionScheduled = util.Ptr(time.Now())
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
