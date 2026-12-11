package v0

import (
	"context"
	"fmt"
	"reflect"

	k8serrors "k8s.io/apimachinery/pkg/api/errors"
	"k8s.io/apimachinery/pkg/api/meta"
	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"
	"k8s.io/apimachinery/pkg/apis/meta/v1/unstructured"
	"k8s.io/apimachinery/pkg/runtime/schema"
	"k8s.io/client-go/dynamic"

	kube "github.com/threeport/threeport/pkg/kube/v0"
)

// A control plane owns cluster-scoped objects of its own: the threeport agent's
// and the controllers' ClusterRole objects, and the ClusterRoleBinding objects
// named with its namespace.  Each carries LabelControlPlane set to the control
// plane's name, and so does the control plane's namespace, so a blue-green
// stands up the new control plane's copies beside the old ones and then
// removes the old copies by that label.  Objects that predate the label are
// left for a hand cleanup.

var (
	// clusterRoleGVR is the rbac v1 cluster roles resource.
	clusterRoleGVR = schema.GroupVersionResource{Group: "rbac.authorization.k8s.io", Version: "v1", Resource: "clusterroles"}
	// clusterRoleBindingGVR is the rbac v1 cluster role bindings resource.
	clusterRoleBindingGVR = schema.GroupVersionResource{Group: "rbac.authorization.k8s.io", Version: "v1", Resource: "clusterrolebindings"}
)

// controlPlaneClusterRoleName returns the name of the ClusterRole base names
// for this control plane.  The installer of an agent with no control plane
// name keeps the shared name.
func (cpi *ControlPlaneInstaller) controlPlaneClusterRoleName(base string) string {
	return controlPlaneClusterRoleNameFor(cpi.Opts.ControlPlaneName, base)
}

// controlPlaneClusterRoleNameFor returns the name of the ClusterRole base names
// for the control plane controlPlaneName.
func controlPlaneClusterRoleNameFor(controlPlaneName, base string) string {
	if controlPlaneName == "" {
		return base
	}
	return controlPlaneName + "-" + base
}

// labelForControlPlane sets LabelControlPlane on object to this control plane's
// name.  An installer with no control plane name sets nothing.
func (cpi *ControlPlaneInstaller) labelForControlPlane(object *unstructured.Unstructured) {
	labelForControlPlane(object, cpi.Opts.ControlPlaneName)
}

// labelForControlPlane sets LabelControlPlane on object to controlPlaneName.
func labelForControlPlane(object *unstructured.Unstructured, controlPlaneName string) {
	if controlPlaneName == "" {
		return
	}
	labels := object.GetLabels()
	if labels == nil {
		labels = map[string]string{}
	}
	labels[LabelControlPlane] = controlPlaneName
	object.SetLabels(labels)
}

// replaceBindingForAnotherRole deletes the existing binding of the name binding
// has when it grants another role.  The role a binding grants cannot be
// changed, so a binding that moves to a control plane's own role is created
// again.
func replaceBindingForAnotherRole(
	binding *unstructured.Unstructured,
	kubeClient dynamic.Interface,
) error {
	gvr, ok := bindingResource(binding.GetKind())
	if !ok {
		return nil
	}
	resource := kubeClient.Resource(gvr).Namespace(binding.GetNamespace())
	existing, err := resource.Get(context.Background(), binding.GetName(), metav1.GetOptions{})
	if k8serrors.IsNotFound(err) {
		return nil
	}
	if err != nil {
		return fmt.Errorf("failed to get %s %s: %w", binding.GetKind(), binding.GetName(), err)
	}
	if reflect.DeepEqual(existing.Object["roleRef"], binding.Object["roleRef"]) {
		return nil
	}
	if err := resource.Delete(context.Background(), binding.GetName(), metav1.DeleteOptions{}); err != nil && !k8serrors.IsNotFound(err) {
		return fmt.Errorf("failed to delete %s %s that grants another role: %w", binding.GetKind(), binding.GetName(), err)
	}

	return nil
}

// bindingResource returns the resource of a binding kind.
func bindingResource(kind string) (schema.GroupVersionResource, bool) {
	switch kind {
	case "ClusterRoleBinding":
		return clusterRoleBindingGVR, true
	case "RoleBinding":
		return schema.GroupVersionResource{Group: "rbac.authorization.k8s.io", Version: "v1", Resource: "rolebindings"}, true
	}
	return schema.GroupVersionResource{}, false
}

// DeleteReplacedControlPlane deletes namespace, the namespace of a control
// plane a blue-green replaced, and then the cluster-scoped objects labeled
// with the control plane name the namespace records.  A namespace that
// predates the label is deleted alone, and one already gone is success.
func DeleteReplacedControlPlane(
	kubeClient dynamic.Interface,
	mapper *meta.RESTMapper,
	namespace string,
) error {
	// read the name of the control plane the namespace belongs to
	recorded, err := kubeClient.Resource(namespaceGVR).Get(context.Background(), namespace, metav1.GetOptions{})
	if k8serrors.IsNotFound(err) {
		return nil
	}
	if err != nil {
		return fmt.Errorf("failed to get namespace %s: %w", namespace, err)
	}
	controlPlaneName := recorded.GetLabels()[LabelControlPlane]

	// delete the namespace, then what the control plane owns outside it
	if err := DeleteNamespaces(kubeClient, mapper, []string{namespace}); err != nil {
		return err
	}
	if controlPlaneName == "" {
		return nil
	}

	return DeleteControlPlaneClusterObjects(kubeClient, mapper, controlPlaneName)
}

// DeleteControlPlaneClusterObjects deletes the objects labeled with the
// control plane controlPlaneName: its namespaces, which it waits for, then its
// ClusterRole objects, then its ClusterRoleBinding objects.  The namespace of
// the support services operator and the operator's binding are shared and
// never deleted here.
func DeleteControlPlaneClusterObjects(
	kubeClient dynamic.Interface,
	mapper *meta.RESTMapper,
	controlPlaneName string,
) error {
	if controlPlaneName == "" {
		return fmt.Errorf("no control plane name to select the objects to delete by")
	}
	selector := metav1.ListOptions{LabelSelector: LabelControlPlane + "=" + controlPlaneName}

	// delete the namespaces and wait until they are gone
	namespaces, err := kubeClient.Resource(namespaceGVR).List(context.Background(), selector)
	if err != nil {
		return fmt.Errorf("failed to list namespaces of control plane %s: %w", controlPlaneName, err)
	}
	var names []string
	for _, namespace := range namespaces.Items {
		if namespace.GetName() == RuntimeNamespace {
			continue
		}
		names = append(names, namespace.GetName())
	}
	if err := DeleteNamespaces(kubeClient, mapper, names); err != nil {
		return fmt.Errorf("failed to delete namespaces of control plane %s: %w", controlPlaneName, err)
	}

	// delete the roles, then the bindings
	if err := deleteLabeled(kubeClient, clusterRoleGVR, "ClusterRole", selector, controlPlaneName, ""); err != nil {
		return err
	}
	if err := deleteLabeled(kubeClient, clusterRoleBindingGVR, "ClusterRoleBinding", selector, controlPlaneName, SupportServicesOperatorManagerBindingName); err != nil {
		return err
	}
	fmt.Printf("Info: deleted the cluster objects of control plane %s\n", controlPlaneName)

	return nil
}

// deleteLabeled deletes each cluster-scoped object of a resource selector
// lists, except the object named keep.
func deleteLabeled(
	kubeClient dynamic.Interface,
	gvr schema.GroupVersionResource,
	kind string,
	selector metav1.ListOptions,
	controlPlaneName string,
	keep string,
) error {
	listed, err := kubeClient.Resource(gvr).List(context.Background(), selector)
	if err != nil {
		return fmt.Errorf("failed to list %s objects of control plane %s: %w", kind, controlPlaneName, err)
	}
	for _, object := range listed.Items {
		if keep != "" && object.GetName() == keep {
			continue
		}
		if err := kubeClient.Resource(gvr).Delete(context.Background(), object.GetName(), metav1.DeleteOptions{}); err != nil && !k8serrors.IsNotFound(err) {
			return fmt.Errorf("failed to delete %s %s of control plane %s: %w", kind, object.GetName(), controlPlaneName, err)
		}
	}

	return nil
}

// applyClusterRoleBinding creates or updates binding, created again when it
// already exists and grants another role.
func applyClusterRoleBinding(
	binding *unstructured.Unstructured,
	kubeClient dynamic.Interface,
	mapper *meta.RESTMapper,
) error {
	if err := replaceBindingForAnotherRole(binding, kubeClient); err != nil {
		return err
	}
	if _, err := kube.CreateOrUpdateResource(binding, kubeClient, *mapper); err != nil {
		return fmt.Errorf("failed to create cluster role binding %s: %w", binding.GetName(), err)
	}

	return nil
}
