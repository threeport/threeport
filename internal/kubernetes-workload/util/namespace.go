package util

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"net/url"

	kubeerr "k8s.io/apimachinery/pkg/api/errors"
	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"
	"k8s.io/apimachinery/pkg/apis/meta/v1/unstructured"
	"k8s.io/client-go/dynamic"

	"github.com/threeport/threeport/internal/agent"
	agentapi "github.com/threeport/threeport/pkg/agent/api/v1alpha1"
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
	kubeClient dynamic.Interface,
) (bool, error) {
	// check the helm workload instances released into the namespace
	helmWorkloadInstances, err := client.GetHelmWorkloadInstancesByQueryString(
		r.APIClient,
		r.APIServer,
		releaseNamespaceQuery(workload.KubernetesRuntimeInstanceID, namespace),
	)
	if err != nil {
		return false, fmt.Errorf("failed to get helm workload instances in namespace %s: %w", namespace, err)
	}
	for _, helmWorkloadInstance := range *helmWorkloadInstances {
		if *helmWorkloadInstance.ID == workload.HelmWorkloadInstanceID {
			continue
		}
		installed, err := helmReleaseInstalled(&helmWorkloadInstance, kubeClient)
		if err != nil {
			return false, err
		}
		if installed {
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

// releaseNamespaceQuery returns the query string that lists the helm workload
// instances released into a namespace of a kubernetes runtime.
//
// The API returns a single page, so the namespace is part of the filter: an
// instance pushed off the page would go unseen.  The query binder accepts only
// the lowercased field name as a key, and answers any other spelling with 400.
func releaseNamespaceQuery(kubernetesRuntimeInstanceID uint, namespace string) string {
	return fmt.Sprintf(
		"kubernetesruntimeinstanceid=%d&releasenamespace=%s",
		kubernetesRuntimeInstanceID,
		url.QueryEscape(namespace),
	)
}

// helmReleaseInstalled reports whether a helm workload instance has, or is
// about to have, a release in its cluster.
func helmReleaseInstalled(
	helmWorkloadInstance *api.HelmWorkloadInstance,
	kubeClient dynamic.Interface,
) (bool, error) {
	// an instance that is not being deleted keeps its release
	if helmWorkloadInstance.DeletionScheduled == nil {
		return true, nil
	}

	// the ThreeportWorkload is deleted right after the release is uninstalled
	threeportWorkloadName, err := agent.ThreeportWorkloadName(
		*helmWorkloadInstance.ID,
		agent.HelmWorkloadInstanceType,
	)
	if err != nil {
		return false, fmt.Errorf("failed to determine threeport workload resource name: %w", err)
	}
	threeportWorkload, err := kubeClient.
		Resource(agentapi.ThreeportWorkloadGVR).
		Get(context.Background(), threeportWorkloadName, metav1.GetOptions{})
	if kubeerr.IsNotFound(err) {
		return false, nil
	}
	if err != nil {
		return false, fmt.Errorf("failed to get ThreeportWorkload resource %s: %w", threeportWorkloadName, err)
	}

	// a finalizer can hold the deleted resource for a while
	return threeportWorkload.GetDeletionTimestamp() == nil, nil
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
