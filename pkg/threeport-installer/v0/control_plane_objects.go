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
	"k8s.io/apimachinery/pkg/types"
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

// ReplacedControlPlaneAnnotation, on the namespace of the control plane a
// blue-green stood up, names the control plane it replaced while the cleanup
// of that control plane's objects runs.  The replaced namespace records the
// name on its label, and that namespace is deleted first, so a cleanup that
// fails after the delete reads the name from here when it runs again.
const ReplacedControlPlaneAnnotation = "threeport.io/replaced-control-plane"

// DeleteReplacedControlPlane deletes namespace, the namespace of a control
// plane a blue-green replaced, and then the cluster-scoped objects labeled
// with the control plane name the namespace records.  newNamespace, the
// namespace of the control plane that replaced it, holds that name until the
// cleanup finishes, so a retry after a failure finishes it.  A namespace that
// predates the label is deleted alone, and one already gone is success.
func DeleteReplacedControlPlane(
	kubeClient dynamic.Interface,
	mapper *meta.RESTMapper,
	namespace string,
	newNamespace string,
) error {
	// read the name of the control plane the namespace belongs to
	controlPlaneName := ""
	replaced, err := kubeClient.Resource(namespaceGVR).Get(context.Background(), namespace, metav1.GetOptions{})
	switch {
	case k8serrors.IsNotFound(err):
		replaced = nil
	case err != nil:
		return fmt.Errorf("failed to get namespace %s: %w", namespace, err)
	default:
		controlPlaneName = replaced.GetLabels()[LabelControlPlane]
	}

	// read the control plane the new namespace belongs to, and the name a
	// cleanup that ran before recorded there
	replacingName := ""
	if newNamespace != "" {
		replacing, err := kubeClient.Resource(namespaceGVR).Get(context.Background(), newNamespace, metav1.GetOptions{})
		if err != nil && !k8serrors.IsNotFound(err) {
			return fmt.Errorf("failed to get namespace %s: %w", newNamespace, err)
		}
		if err == nil {
			replacingName = replacing.GetLabels()[LabelControlPlane]
			if controlPlaneName == "" {
				controlPlaneName = replacing.GetAnnotations()[ReplacedControlPlaneAnnotation]
			}
		}
	}

	// keep the name on the new namespace, then delete the replaced namespace
	if replaced != nil {
		if controlPlaneName != "" && newNamespace != "" {
			if err := annotateReplacedControlPlane(kubeClient, newNamespace, &controlPlaneName); err != nil {
				return err
			}
		}
		if err := DeleteNamespaces(kubeClient, mapper, []string{namespace}); err != nil {
			return err
		}
	}
	if controlPlaneName == "" {
		return nil
	}

	// a control plane that kept its name and moved to another namespace shares
	// its roles and its label with the one it replaced, so only the bindings
	// for accounts in the replaced namespace are the replaced control plane's
	if controlPlaneName == replacingName {
		if err := deleteNamespaceBindings(kubeClient, controlPlaneName, namespace); err != nil {
			return err
		}
	} else if err := DeleteControlPlaneClusterObjects(kubeClient, mapper, controlPlaneName); err != nil {
		return err
	}

	// drop the record once the cleanup is done
	if newNamespace == "" {
		return nil
	}

	return annotateReplacedControlPlane(kubeClient, newNamespace, nil)
}

// deleteNamespaceBindings deletes the ClusterRoleBinding objects labeled with
// controlPlaneName whose ServiceAccount subjects are all in namespace.  A
// binding's name says nothing reliable about its namespace, as one namespace
// name may begin with another's, so the subjects decide.  The shared support
// services operator's binding is never deleted, as DeleteControlPlaneClusterObjects
// leaves it.
func deleteNamespaceBindings(kubeClient dynamic.Interface, controlPlaneName, namespace string) error {
	selector := metav1.ListOptions{LabelSelector: LabelControlPlane + "=" + controlPlaneName}
	listed, err := kubeClient.Resource(clusterRoleBindingGVR).List(context.Background(), selector)
	if err != nil {
		return fmt.Errorf("failed to list the cluster role bindings of control plane %s: %w", controlPlaneName, err)
	}
	for _, binding := range listed.Items {
		if binding.GetName() == SupportServicesOperatorManagerBindingName || !bindsOnlyNamespace(binding, namespace) {
			continue
		}
		if err := kubeClient.Resource(clusterRoleBindingGVR).Delete(context.Background(), binding.GetName(), metav1.DeleteOptions{}); err != nil && !k8serrors.IsNotFound(err) {
			return fmt.Errorf("failed to delete cluster role binding %s: %w", binding.GetName(), err)
		}
	}

	return nil
}

// bindsOnlyNamespace reports whether binding has a ServiceAccount subject and
// every ServiceAccount subject it has is in namespace.
func bindsOnlyNamespace(binding unstructured.Unstructured, namespace string) bool {
	subjects, _, _ := unstructured.NestedSlice(binding.Object, "subjects")
	found := false
	for _, subject := range subjects {
		fields, ok := subject.(map[string]interface{})
		if !ok || fields["kind"] != "ServiceAccount" {
			continue
		}
		if fields["namespace"] != namespace {
			return false
		}
		found = true
	}

	return found
}

// annotateReplacedControlPlane sets ReplacedControlPlaneAnnotation on
// namespace to controlPlaneName, or removes it when controlPlaneName is nil.
// A namespace that is gone records nothing.
func annotateReplacedControlPlane(kubeClient dynamic.Interface, namespace string, controlPlaneName *string) error {
	value := "null"
	if controlPlaneName != nil {
		value = fmt.Sprintf("%q", *controlPlaneName)
	}
	patch := fmt.Appendf(nil, `{"metadata":{"annotations":{%q:%s}}}`, ReplacedControlPlaneAnnotation, value)
	_, err := kubeClient.Resource(namespaceGVR).Patch(context.Background(), namespace, types.MergePatchType, patch, metav1.PatchOptions{})
	if err != nil && !k8serrors.IsNotFound(err) {
		return fmt.Errorf("failed to record the replaced control plane on namespace %s: %w", namespace, err)
	}

	return nil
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
