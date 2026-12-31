package v0

import (
	"strconv"
	"strings"
	"testing"

	"github.com/stretchr/testify/require"
	"gorm.io/datatypes"
	"k8s.io/apimachinery/pkg/apis/meta/v1/unstructured"

	v0 "github.com/threeport/threeport/pkg/api/v0"
	util "github.com/threeport/threeport/pkg/util/v0"
)

// TestManagedNamespaceNameStable checks that one instance always gets the same
// namespace, and that a long name still ends with that instance's id.
func TestManagedNamespaceNameStable(t *testing.T) {
	// the same instance returns one name
	id := uint(1219111753715908609)
	first := managedNamespaceName("my-app", id)
	second := managedNamespaceName("my-app", id)
	if first != second {
		t.Fatalf("retry got %q then %q", first, second)
	}
	if managedNamespaceName("my-app", id+1) == first {
		t.Fatalf("a different instance reused %q", first)
	}
	if len(first) == 0 || len(first) > 63 {
		t.Fatalf("namespace length %d", len(first))
	}

	long := managedNamespaceName(strings.Repeat("n", 80), id)
	if len(long) > 63 {
		t.Fatalf("long name length %d", len(long))
	}
	if !strings.HasSuffix(long, "-"+strconv.FormatUint(uint64(id), 10)) {
		t.Fatalf("long name %q dropped the instance id", long)
	}
}

// workloadResources wraps manifests as workload resource instances.
func workloadResources(manifests ...string) *[]v0.KubernetesWorkloadResourceInstance {
	resources := []v0.KubernetesWorkloadResourceInstance{}
	for _, manifest := range manifests {
		resources = append(resources, v0.KubernetesWorkloadResourceInstance{
			JSONDefinition: util.Ptr(datatypes.JSON(manifest)),
		})
	}

	return &resources
}

// placements returns namespace/name for each resource, in order.
func placements(t *testing.T, resources *[]v0.KubernetesWorkloadResourceInstance) []string {
	t.Helper()

	// read the namespace and name back from the JSON definition
	var placed []string
	for _, resource := range *resources {
		object := &unstructured.Unstructured{}
		require.NoError(t, object.UnmarshalJSON(*resource.JSONDefinition))
		placed = append(placed, object.GetNamespace()+"/"+object.GetName())
	}

	return placed
}

// clusterRoleIsClusterScoped reports every kind but ClusterRole as namespaced.
func clusterRoleIsClusterScoped(jsonDef string) (bool, error) {
	return !strings.Contains(jsonDef, `"ClusterRole"`), nil
}

const (
	configMapOne = `{"apiVersion":"v1","kind":"ConfigMap","metadata":{"name":"one"}}`
	configMapTwo = `{"apiVersion":"v1","kind":"ConfigMap","metadata":{"name":"two","namespace":"elsewhere"}}`
	clusterRole  = `{"apiVersion":"rbac.authorization.k8s.io/v1","kind":"ClusterRole","metadata":{"name":"role"}}`
	namespaceOwn = `{"apiVersion":"v1","kind":"Namespace","metadata":{"name":"own"}}`
)

// TestSetNamespacesWith_KeepsDeclaredOrder covers a namespace threeport adds:
// it comes first, and the resources follow in the order they were declared.
func TestSetNamespacesWith_KeepsDeclaredOrder(t *testing.T) {
	// place resources that carry no namespace
	placed, err := SetNamespacesWith(
		workloadResources(configMapOne, configMapTwo, clusterRole),
		util.Ptr("app"),
		util.Ptr(uint(7)),
		clusterRoleIsClusterScoped,
	)
	require.NoError(t, err)

	// the order decides what is deleted before what
	require.Equal(t, []string{"/app-7", "app-7/one", "app-7/two", "/role"}, placements(t, placed))
}

// TestPlaceInNamespace_AddsNoNamespace covers resources bound for a namespace
// something else owns.
func TestPlaceInNamespace_AddsNoNamespace(t *testing.T) {
	// place namespaced and cluster-scoped resources
	placed, err := PlaceInNamespace(
		workloadResources(configMapOne, configMapTwo, clusterRole),
		"shared",
		clusterRoleIsClusterScoped,
	)
	require.NoError(t, err)

	// each namespaced resource moves, and no namespace joins the list
	require.Equal(t, []string{"shared/one", "shared/two", "/role"}, placements(t, placed))
}

// TestPlaceInNamespace_RejectsANamespace covers a manifest that would take
// ownership of a namespace.
func TestPlaceInNamespace_RejectsANamespace(t *testing.T) {
	_, err := PlaceInNamespace(
		workloadResources(configMapOne, namespaceOwn),
		"shared",
		clusterRoleIsClusterScoped,
	)
	require.ErrorIs(t, err, ErrNamespaceIncluded)
}
