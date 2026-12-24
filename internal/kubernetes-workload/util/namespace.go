package util

import (
	"encoding/json"
	"errors"
	"fmt"

	"k8s.io/apimachinery/pkg/apis/meta/v1/unstructured"

	api "github.com/threeport/threeport/pkg/api/v0"
	client "github.com/threeport/threeport/pkg/client/v0"
	controller "github.com/threeport/threeport/pkg/controller/v0"
	tp_errors "github.com/threeport/threeport/pkg/errors/v0"
	event "github.com/threeport/threeport/pkg/event/v0"
	util "github.com/threeport/threeport/pkg/util/v0"
)

// NamespaceKind is the kind a definition uses to manage its own namespace.
const NamespaceKind = "Namespace"

// sharedNamespaceErrorReason is the event reason for a workload that can't
// deploy into the namespace it shares.
const sharedNamespaceErrorReason = "SharedNamespaceError"

// ErrNamespaceOwnerNotReady means the workload that owns a shared namespace
// has not created it yet.
var ErrNamespaceOwnerNotReady = errors.New("namespace owner has not created its namespace")

// SharedNamespaceError is a failure to use a shared namespace, recorded as a
// warning on the instance so the user who created it sees why.
func SharedNamespaceError(message string) error {
	return &tp_errors.ErrWithEvent{
		Message: message,
		Event: api.Event{
			Type:   util.Ptr(event.TypeWarning),
			Reason: util.Ptr(sharedNamespaceErrorReason),
			Note:   util.Ptr(message),
		},
	}
}

// GetSharedNamespace returns the namespace that a kubernetes workload instance
// owns and another workload deploys into, or "" when no owner is given.
func GetSharedNamespace(
	r *controller.Reconciler,
	namespaceKubernetesWorkloadInstanceID *uint,
) (string, error) {
	// an instance that names no owner has its own namespace
	if namespaceKubernetesWorkloadInstanceID == nil {
		return "", nil
	}
	ownerID := *namespaceKubernetesWorkloadInstanceID

	// read the owner before its resources, so a reconciled owner has them all
	owner, err := client.GetKubernetesWorkloadInstanceByID(r.APIClient, r.APIServer, ownerID)
	if err != nil {
		return "", fmt.Errorf("failed to get namespace owner with ID %d: %w", ownerID, err)
	}
	ownerResourceInstances, err := client.GetKubernetesWorkloadResourceInstancesByID(
		r.APIClient,
		r.APIServer,
		ownerID,
	)
	if err != nil {
		return "", fmt.Errorf("failed to get resources of namespace owner with ID %d: %w", ownerID, err)
	}

	// find the namespace the owner deployed
	var jsonDefinitions [][]byte
	for _, resourceInstance := range *ownerResourceInstances {
		jsonDefinitions = append(jsonDefinitions, *resourceInstance.JSONDefinition)
	}
	namespace, err := ManagedNamespace(jsonDefinitions)
	if err != nil {
		return "", fmt.Errorf("failed to find namespace of owner with ID %d: %w", ownerID, err)
	}
	if namespace != "" {
		return namespace, nil
	}

	// an owner with only cluster-scoped resources never creates a namespace
	if owner.Reconciled != nil && *owner.Reconciled {
		return "", SharedNamespaceError(fmt.Sprintf(
			"kubernetes workload instance %s has no namespace to deploy into", *owner.Name,
		))
	}

	return "", ErrNamespaceOwnerNotReady
}

// InstalledReleaseNamespace returns the namespace a release was installed into,
// or "" when it is not known.
func InstalledReleaseNamespace(
	r *controller.Reconciler,
	helmWorkloadInstance *api.HelmWorkloadInstance,
) (string, error) {
	// use the namespace recorded after the install
	if util.Deref(helmWorkloadInstance.ReleaseNamespace) != "" {
		return *helmWorkloadInstance.ReleaseNamespace, nil
	}

	// nothing was installed when the owner has no namespace
	shared, err := GetSharedNamespace(r, helmWorkloadInstance.NamespaceKubernetesWorkloadInstanceID)
	var withEvent *tp_errors.ErrWithEvent
	if errors.Is(err, ErrNamespaceOwnerNotReady) || errors.As(err, &withEvent) {
		return "", nil
	}

	return shared, err
}

// ManagedNamespace returns the name of the first Namespace among a set of
// resources, or "" when there is none and threeport manages the namespace.
//
// kube.SetNamespaces makes the same choice for every instance, so this is the
// namespace each instance's namespaced resources are placed in.
func ManagedNamespace(jsonDefinitions [][]byte) (string, error) {
	for _, jsonDefinition := range jsonDefinitions {
		var object map[string]interface{}
		if err := json.Unmarshal(jsonDefinition, &object); err != nil {
			return "", fmt.Errorf("failed to unmarshal resource json: %w", err)
		}
		resource := unstructured.Unstructured{Object: object}
		if object != nil && resource.GetKind() == NamespaceKind {
			return resource.GetName(), nil
		}
	}

	return "", nil
}

// NamespaceWorkload identifies the workload that is about to delete a
// namespace.  One of the two workload instance IDs is set.
type NamespaceWorkload struct {
	KubernetesRuntimeInstanceID  uint
	KubernetesWorkloadInstanceID uint
	HelmWorkloadInstanceID       uint
}

// NamespaceUsedByAnotherWorkload reports whether a workload other than the one
// given uses a namespace in the same kubernetes runtime.
//
// When workloads that share a namespace are deleted together, the last to
// finish has to find it unused, and none may delete it while a helm release is
// still being uninstalled: helm stores the release in the namespace.  So a
// kubernetes workload instance stops counting once its deletion is scheduled,
// and a helm workload instance once its release is uninstalled.
func NamespaceUsedByAnotherWorkload(
	r *controller.Reconciler,
	workload NamespaceWorkload,
	namespace string,
) (bool, error) {
	// check the helm workload instances released into the namespace
	helmWorkloadInstances, err := client.GetHelmWorkloadInstances(r.APIClient, r.APIServer)
	if err != nil {
		return false, fmt.Errorf("failed to get helm workload instances: %w", err)
	}
	for _, helmWorkloadInstance := range *helmWorkloadInstances {
		if *helmWorkloadInstance.ID == workload.HelmWorkloadInstanceID ||
			*helmWorkloadInstance.KubernetesRuntimeInstanceID != workload.KubernetesRuntimeInstanceID ||
			util.Deref(helmWorkloadInstance.ReleaseNamespace) != namespace {
			continue
		}

		// the deletion is acknowledged once the release is uninstalled
		if helmWorkloadInstance.DeletionAcknowledged == nil {
			return true, nil
		}
	}

	// check the kubernetes workload instances in the same runtime
	kubernetesWorkloadInstances, err := client.GetKubernetesWorkloadInstances(r.APIClient, r.APIServer)
	if err != nil {
		return false, fmt.Errorf("failed to get kubernetes workload instances: %w", err)
	}
	for _, kubernetesWorkloadInstance := range *kubernetesWorkloadInstances {
		if *kubernetesWorkloadInstance.ID == workload.KubernetesWorkloadInstanceID ||
			*kubernetesWorkloadInstance.KubernetesRuntimeInstanceID != workload.KubernetesRuntimeInstanceID ||
			kubernetesWorkloadInstance.DeletionScheduled != nil {
			continue
		}
		used, err := kubernetesWorkloadInstanceUsesNamespace(r, &kubernetesWorkloadInstance, namespace)
		if err != nil {
			return false, err
		}
		if used {
			return true, nil
		}
	}

	return false, nil
}

// kubernetesWorkloadInstanceUsesNamespace reports whether a kubernetes workload
// instance deployed a namespace or a resource in it, or is about to.
func kubernetesWorkloadInstanceUsesNamespace(
	r *controller.Reconciler,
	kubernetesWorkloadInstance *api.KubernetesWorkloadInstance,
	namespace string,
) (bool, error) {
	// check the resources it deployed
	resourceInstances, err := client.GetKubernetesWorkloadResourceInstancesByID(
		r.APIClient,
		r.APIServer,
		*kubernetesWorkloadInstance.ID,
	)
	if err != nil {
		return false, fmt.Errorf("failed to get resources of kubernetes workload instance with ID %d: %w", *kubernetesWorkloadInstance.ID, err)
	}
	for _, resourceInstance := range *resourceInstances {
		object := &unstructured.Unstructured{}
		if err := object.UnmarshalJSON(*resourceInstance.JSONDefinition); err != nil {
			return false, fmt.Errorf("failed to unmarshal kubernetes workload resource instance with ID %d: %w", *resourceInstance.ID, err)
		}
		if object.GetNamespace() == namespace ||
			(object.GetKind() == NamespaceKind && object.GetName() == namespace) {
			return true, nil
		}
	}
	if len(*resourceInstances) > 0 {
		return false, nil
	}

	// an instance with no resources yet deploys what its definition declares
	resourceDefinitions, err := client.GetKubernetesWorkloadResourceDefinitionsByID(
		r.APIClient,
		r.APIServer,
		*kubernetesWorkloadInstance.KubernetesWorkloadDefinitionID,
	)
	if err != nil {
		return false, fmt.Errorf("failed to get resource definitions of kubernetes workload instance with ID %d: %w", *kubernetesWorkloadInstance.ID, err)
	}
	var jsonDefinitions [][]byte
	for _, resourceDefinition := range *resourceDefinitions {
		jsonDefinitions = append(jsonDefinitions, *resourceDefinition.JSONDefinition)
	}
	declared, err := ManagedNamespace(jsonDefinitions)
	if err != nil {
		return false, fmt.Errorf("failed to find namespace of kubernetes workload instance with ID %d: %w", *kubernetesWorkloadInstance.ID, err)
	}

	return declared == namespace, nil
}
