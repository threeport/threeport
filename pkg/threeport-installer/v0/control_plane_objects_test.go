package v0

import (
	"context"
	"fmt"
	"testing"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"
	"k8s.io/apimachinery/pkg/apis/meta/v1/unstructured"
	"k8s.io/apimachinery/pkg/runtime"
	"k8s.io/apimachinery/pkg/runtime/schema"
	dynamicfake "k8s.io/client-go/dynamic/fake"
	k8stesting "k8s.io/client-go/testing"
)

// clusterObjectsClient returns a dynamic client that lists namespaces and the
// cluster RBAC kinds, seeded with objects.
func clusterObjectsClient(objects ...runtime.Object) *dynamicfake.FakeDynamicClient {
	scheme := runtime.NewScheme()
	for _, listKind := range []schema.GroupVersionKind{
		{Version: "v1", Kind: "NamespaceList"},
		{Group: "rbac.authorization.k8s.io", Version: "v1", Kind: "ClusterRoleList"},
		{Group: "rbac.authorization.k8s.io", Version: "v1", Kind: "ClusterRoleBindingList"},
	} {
		scheme.AddKnownTypeWithName(listKind, &unstructured.UnstructuredList{})
	}

	return dynamicfake.NewSimpleDynamicClient(scheme, objects...)
}

// controlPlaneTestInstaller returns an installer for the control plane name,
// in the namespace of that name, as a blue-green names it.
func controlPlaneTestInstaller(name string) *ControlPlaneInstaller {
	cpi := componentsTestInstaller()
	cpi.Opts.Name = name
	cpi.Opts.Namespace = name
	cpi.Opts.ControlPlaneName = name

	return cpi
}

// labeledNamespace returns a namespace labeled with the control plane name, or
// unlabeled when the name is empty.
func labeledNamespace(name, controlPlaneName string) *unstructured.Unstructured {
	namespace := &unstructured.Unstructured{Object: map[string]interface{}{
		"apiVersion": "v1",
		"kind":       "Namespace",
		"metadata":   map[string]interface{}{"name": name},
	}}
	labelForControlPlane(namespace, controlPlaneName)

	return namespace
}

// clusterObjectNames returns the names of the objects of a cluster resource.
func clusterObjectNames(t *testing.T, kubeClient *dynamicfake.FakeDynamicClient, gvr schema.GroupVersionResource) []string {
	t.Helper()
	listed, err := kubeClient.Resource(gvr).List(context.Background(), metav1.ListOptions{})
	require.NoError(t, err)
	var names []string
	for _, object := range listed.Items {
		names = append(names, object.GetName())
	}

	return names
}

// TestEachControlPlaneOwnsItsClusterRoles covers two control planes on one
// cluster, as a blue-green leaves them: each has its own agent and controller
// ClusterRole objects, named with it and labeled with it, its bindings grant
// its own roles, and its namespace is labeled with it.  Removing one deletes
// its namespace and its cluster objects, and leaves the other's and the
// support services operator's binding.
func TestEachControlPlaneOwnsItsClusterRoles(t *testing.T) {
	kubeClient := clusterObjectsClient()
	mapper := testComponentMapper()
	for _, name := range []string{"blue", "green"} {
		cpi := controlPlaneTestInstaller(name)
		require.NoError(t, cpi.UpdateThreeportAgentDeployment(kubeClient, &mapper))
		_, err := cpi.ensureNatsCredentials(kubeClient)
		require.NoError(t, err)
		require.NoError(t, cpi.InstallThreeportControllers(kubeClient, &mapper, nil))
		_, err = kubeClient.Resource(namespaceGVR).Create(context.Background(), labeledNamespace(name, name), metav1.CreateOptions{})
		require.NoError(t, err)
	}

	// assert each control plane's roles carry its name and label
	for _, name := range []string{"blue", "green"} {
		for _, base := range []string{
			agentManagerClusterRoleName,
			agentMetricsReaderClusterRoleName,
			agentProxyClusterRoleName,
			threeportWorkloadsClusterRoleName,
		} {
			role, err := kubeClient.Resource(clusterRoleGVR).Get(context.Background(), name+"-"+base, metav1.GetOptions{})
			require.NoError(t, err, "role %s of %s", base, name)
			assert.Equal(t, name, role.GetLabels()[LabelControlPlane])
		}
	}

	// assert each binding grants its own control plane's role and is labeled
	bindings, err := kubeClient.Resource(clusterRoleBindingGVR).List(context.Background(), metav1.ListOptions{})
	require.NoError(t, err)
	require.NotEmpty(t, bindings.Items)
	for _, binding := range bindings.Items {
		owner := binding.GetLabels()[LabelControlPlane]
		require.Contains(t, []string{"blue", "green"}, owner, "binding %s", binding.GetName())
		assert.Contains(t, binding.GetName(), owner)
		role, _, _ := unstructured.NestedString(binding.Object, "roleRef", "name")
		if role != clusterAdminClusterRoleName {
			assert.Equal(t, owner+"-", role[:len(owner)+1], "binding %s grants %s", binding.GetName(), role)
		}
	}

	// the operator binding names blue until the in-place step moves it
	operatorBinding := &unstructured.Unstructured{Object: map[string]interface{}{
		"apiVersion": "rbac.authorization.k8s.io/v1",
		"kind":       "ClusterRoleBinding",
		"metadata":   map[string]interface{}{"name": SupportServicesOperatorManagerBindingName},
	}}
	labelForControlPlane(operatorBinding, "blue")
	_, err = kubeClient.Resource(clusterRoleBindingGVR).Create(context.Background(), operatorBinding, metav1.CreateOptions{})
	require.NoError(t, err)

	// assert removing blue leaves green and the operator binding
	require.NoError(t, DeleteReplacedControlPlane(kubeClient, &mapper, "blue", "green"))
	assert.Equal(t, []string{"green"}, clusterObjectNames(t, kubeClient, namespaceGVR))
	for _, role := range clusterObjectNames(t, kubeClient, clusterRoleGVR) {
		assert.Contains(t, role, "green-")
	}
	assert.Len(t, clusterObjectNames(t, kubeClient, clusterRoleGVR), 4)
	for _, binding := range clusterObjectNames(t, kubeClient, clusterRoleBindingGVR) {
		if binding != SupportServicesOperatorManagerBindingName {
			assert.Contains(t, binding, "green-")
		}
	}
	assert.Contains(t, clusterObjectNames(t, kubeClient, clusterRoleBindingGVR), SupportServicesOperatorManagerBindingName)

	// assert a retry after the namespace is gone is success
	require.NoError(t, DeleteReplacedControlPlane(kubeClient, &mapper, "blue", "green"))

	// assert deleting green removes its roles and bindings
	green := controlPlaneTestInstaller("green")
	require.NoError(t, green.DeleteControlPlaneRoleBindings(kubeClient, &mapper))
	assert.Empty(t, clusterObjectNames(t, kubeClient, clusterRoleGVR))
	assert.Equal(t, []string{SupportServicesOperatorManagerBindingName}, clusterObjectNames(t, kubeClient, clusterRoleBindingGVR))
}

// TestANamespaceThatPredatesTheLabelIsDeletedAlone covers a control plane
// installed before its objects were labeled: its namespace is deleted, and its
// cluster objects, which the label does not name, are left for a hand cleanup.
func TestANamespaceThatPredatesTheLabelIsDeletedAlone(t *testing.T) {
	shared := &unstructured.Unstructured{Object: map[string]interface{}{
		"apiVersion": "rbac.authorization.k8s.io/v1",
		"kind":       "ClusterRole",
		"metadata":   map[string]interface{}{"name": agentManagerClusterRoleName},
	}}
	kubeClient := clusterObjectsClient(labeledNamespace("threeport-control-plane", ""), shared)
	mapper := testComponentMapper()
	require.NoError(t, DeleteReplacedControlPlane(kubeClient, &mapper, "threeport-control-plane", ""))
	assert.Empty(t, clusterObjectNames(t, kubeClient, namespaceGVR))
	assert.Equal(t, []string{agentManagerClusterRoleName}, clusterObjectNames(t, kubeClient, clusterRoleGVR))

	// assert the cleanup refuses to select by an empty name
	require.Error(t, DeleteControlPlaneClusterObjects(kubeClient, &mapper, ""))
}

// TestTheControlPlaneNamespaceNamesItsControlPlane covers the namespace a
// control plane installs into, which carries its name, and the shared runtime
// namespace, which does not.
func TestTheControlPlaneNamespaceNamesItsControlPlane(t *testing.T) {
	mapper := testComponentMapper()
	for namespace, want := range map[string]string{"green": "green", RuntimeNamespace: ""} {
		kubeClient := clusterObjectsClient()
		cpi := controlPlaneTestInstaller("green")
		cpi.Opts.Namespace = namespace
		require.NoError(t, cpi.CreateThreeportControlPlaneNamespace(kubeClient, &mapper))
		created, err := kubeClient.Resource(namespaceGVR).Get(context.Background(), namespace, metav1.GetOptions{})
		require.NoError(t, err)
		assert.Equal(t, want, created.GetLabels()[LabelControlPlane], "namespace %s", namespace)
	}
}

// TestABindingThatMovesToItsControlPlanesRoleIsCreatedAgain covers a control
// plane installed before it had roles of its own: the role a binding grants
// cannot be changed, so the binding is deleted and created with its control
// plane's role.  A binding that already grants that role is updated.
func TestABindingThatMovesToItsControlPlanesRoleIsCreatedAgain(t *testing.T) {
	namespace := "green"
	name := namespace + "-" + ThreeportControlPlaneControllerName + "-threeportworkloads"
	existing := &unstructured.Unstructured{Object: map[string]interface{}{
		"apiVersion": "rbac.authorization.k8s.io/v1",
		"kind":       "ClusterRoleBinding",
		"metadata":   map[string]interface{}{"name": name},
		"roleRef": map[string]interface{}{
			"apiGroup": "rbac.authorization.k8s.io",
			"kind":     "ClusterRole",
			"name":     threeportWorkloadsClusterRoleName,
		},
	}}
	kubeClient := clusterObjectsClient(existing)
	mapper := testComponentMapper()
	cpi := controlPlaneTestInstaller(namespace)
	cpi.Opts.ControllerList = nil
	require.NoError(t, cpi.ensureControlPlaneControllerAccount(kubeClient, &mapper, namespace))

	// assert the binding was deleted once and grants the control plane's role
	deletes := func() int {
		count := 0
		for _, action := range kubeClient.Actions() {
			if deleted, ok := action.(k8stesting.DeleteAction); ok && deleted.GetResource().Resource == "clusterrolebindings" && deleted.GetName() == name {
				count++
			}
		}
		return count
	}
	assert.Equal(t, 1, deletes())
	binding, err := kubeClient.Resource(clusterRoleBindingGVR).Get(context.Background(), name, metav1.GetOptions{})
	require.NoError(t, err)
	role, _, _ := unstructured.NestedString(binding.Object, "roleRef", "name")
	assert.Equal(t, "green-"+threeportWorkloadsClusterRoleName, role)
	assert.Equal(t, "green", binding.GetLabels()[LabelControlPlane])

	// assert a second install updates the binding in place
	require.NoError(t, cpi.ensureControlPlaneControllerAccount(kubeClient, &mapper, namespace))
	assert.Equal(t, 1, deletes())
}

// TestACleanupThatFailsAfterTheNamespaceIsGoneFinishesOnRetry covers a
// cleanup whose role delete fails once the replaced namespace is gone: the new
// control plane's namespace keeps the replaced control plane's name, so the
// retry deletes what is left and then drops that record.
func TestACleanupThatFailsAfterTheNamespaceIsGoneFinishesOnRetry(t *testing.T) {
	role := &unstructured.Unstructured{Object: map[string]interface{}{
		"apiVersion": "rbac.authorization.k8s.io/v1",
		"kind":       "ClusterRole",
		"metadata":   map[string]interface{}{"name": "blue-" + agentManagerClusterRoleName},
	}}
	labelForControlPlane(role, "blue")
	kubeClient := clusterObjectsClient(labeledNamespace("blue", "blue"), labeledNamespace("green", "green"), role)
	mapper := testComponentMapper()

	// fail the first role delete
	failed := false
	kubeClient.PrependReactor("delete", "clusterroles", func(k8stesting.Action) (bool, runtime.Object, error) {
		if failed {
			return false, nil, nil
		}
		failed = true
		return true, nil, fmt.Errorf("the API server is unavailable")
	})
	require.Error(t, DeleteReplacedControlPlane(kubeClient, &mapper, "blue", "green"))
	assert.Equal(t, []string{"green"}, clusterObjectNames(t, kubeClient, namespaceGVR))
	green, err := kubeClient.Resource(namespaceGVR).Get(context.Background(), "green", metav1.GetOptions{})
	require.NoError(t, err)
	assert.Equal(t, "blue", green.GetAnnotations()[ReplacedControlPlaneAnnotation])

	// assert the retry finishes the cleanup and drops the record
	require.NoError(t, DeleteReplacedControlPlane(kubeClient, &mapper, "blue", "green"))
	assert.Empty(t, clusterObjectNames(t, kubeClient, clusterRoleGVR))
	green, err = kubeClient.Resource(namespaceGVR).Get(context.Background(), "green", metav1.GetOptions{})
	require.NoError(t, err)
	assert.Empty(t, green.GetAnnotations()[ReplacedControlPlaneAnnotation])
}

// TestAControlPlaneThatKeepsItsNameKeepsItsObjects covers a blue-green that
// keeps the control plane's name and moves it to another namespace: both
// namespaces carry the same name, so the cleanup deletes only the replaced
// namespace and the bindings for accounts in it.  It leaves the new namespace,
// the roles the two share, the new bindings, and the shared support services
// operator's binding, whichever namespace name begins with the other.
func TestAControlPlaneThatKeepsItsNameKeepsItsObjects(t *testing.T) {
	for _, namespaces := range [][2]string{
		{"threeport-control-plane", "threeport"},
		{"threeport", "threeport-control-plane"},
		{"blue-threeport", "blue"},
		{"support-services", "threeport"},
	} {
		old, next := namespaces[0], namespaces[1]
		labeled := func(kind, name, subjectNamespace string) *unstructured.Unstructured {
			object := &unstructured.Unstructured{Object: map[string]interface{}{
				"apiVersion": "rbac.authorization.k8s.io/v1",
				"kind":       kind,
				"metadata":   map[string]interface{}{"name": name},
			}}
			if subjectNamespace != "" {
				object.Object["subjects"] = []interface{}{
					map[string]interface{}{"kind": "ServiceAccount", "name": "account", "namespace": subjectNamespace},
					map[string]interface{}{"kind": "User", "name": "serviceAccount:project.svc.id.goog[" + subjectNamespace + "/account]"},
				}
			}
			labelForControlPlane(object, "threeport")
			return object
		}
		controllerBinding := func(namespace string) string {
			return namespace + "-controller-threeportworkloads"
		}
		kubeClient := clusterObjectsClient(
			labeledNamespace(old, "threeport"),
			labeledNamespace(next, "threeport"),
			labeled("ClusterRole", "threeport-"+agentManagerClusterRoleName, ""),
			labeled("ClusterRoleBinding", agentManagerBindingNameFor(old), old),
			labeled("ClusterRoleBinding", agentManagerBindingNameFor(next), next),
			labeled("ClusterRoleBinding", controllerBinding(old), old),
			labeled("ClusterRoleBinding", controllerBinding(next), next),
			labeled("ClusterRoleBinding", SupportServicesOperatorManagerBindingName, "support-services"),
		)
		mapper := testComponentMapper()
		require.NoError(t, DeleteReplacedControlPlane(kubeClient, &mapper, old, next))

		assert.Equal(t, []string{next}, clusterObjectNames(t, kubeClient, namespaceGVR), "moving from %s to %s", old, next)
		assert.Equal(t, []string{"threeport-" + agentManagerClusterRoleName}, clusterObjectNames(t, kubeClient, clusterRoleGVR))
		assert.ElementsMatch(t, []string{
			agentManagerBindingNameFor(next),
			controllerBinding(next),
			SupportServicesOperatorManagerBindingName,
		}, clusterObjectNames(t, kubeClient, clusterRoleBindingGVR), "moving from %s to %s", old, next)
	}
}
