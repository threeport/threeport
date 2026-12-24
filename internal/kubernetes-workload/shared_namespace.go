package kubernetesworkload

import (
	"errors"
	"fmt"
	"slices"
	"strconv"

	"github.com/go-logr/logr"
	"k8s.io/apimachinery/pkg/api/meta"
	"k8s.io/apimachinery/pkg/apis/meta/v1/unstructured"
	"k8s.io/client-go/dynamic"

	"github.com/threeport/threeport/internal/agent"
	workload_util "github.com/threeport/threeport/internal/kubernetes-workload/util"
	api "github.com/threeport/threeport/pkg/api/v0"
	client_lib "github.com/threeport/threeport/pkg/client/lib/v0"
	client "github.com/threeport/threeport/pkg/client/v0"
	controller "github.com/threeport/threeport/pkg/controller/v0"
	kube "github.com/threeport/threeport/pkg/kube/v0"
)

// placeResources sets the namespace on each resource of a workload instance.
// An empty shared namespace places them in the instance's own namespace.
func placeResources(
	k8sWorkloadInstance *api.KubernetesWorkloadInstance,
	resourceInstances *[]api.KubernetesWorkloadResourceInstance,
	shared string,
	isNamespaced func(jsonDef string) (bool, error),
) (*[]api.KubernetesWorkloadResourceInstance, error) {
	// the instance's own namespace is added when it is missing
	if shared == "" {
		return kube.SetNamespacesWith(
			resourceInstances,
			k8sWorkloadInstance.Name,
			k8sWorkloadInstance.ID,
			isNamespaced,
		)
	}

	// the owner holds the shared namespace, so none is added
	placed, err := kube.PlaceInNamespace(resourceInstances, shared, isNamespaced)
	if errors.Is(err, kube.ErrNamespaceIncluded) {
		return nil, workload_util.SharedNamespaceError(fmt.Sprintf(
			"failed to deploy into shared namespace %s: %s", shared, err,
		))
	}

	return placed, err
}

// namespaceOwnerID returns the ID of the workload instance that owns the
// namespace an instance deploys into.
func namespaceOwnerID(k8sWorkloadInstance *api.KubernetesWorkloadInstance) uint {
	// an instance that names no owner is its own
	if k8sWorkloadInstance.NamespaceKubernetesWorkloadInstanceID != nil {
		return *k8sWorkloadInstance.NamespaceKubernetesWorkloadInstanceID
	}

	return *k8sWorkloadInstance.ID
}

// getCollidingKubernetesWorkloadInstanceName returns the name of another kubernetes
// workload instance in the shared namespace that deployed the live object, or "".
func getCollidingKubernetesWorkloadInstanceName(
	r *controller.Reconciler,
	k8sWorkloadInstance *api.KubernetesWorkloadInstance,
	live *unstructured.Unstructured,
) (string, error) {
	// read which instance the live object is labelled for
	holderID, err := strconv.ParseUint(live.GetLabels()[agent.KubernetesWorkloadInstanceLabelKey], 10, 64)
	if err != nil || uint(holderID) == *k8sWorkloadInstance.ID {
		return "", nil
	}

	// a label left by an instance that is gone holds nothing
	holder, err := client.GetKubernetesWorkloadInstanceByID(r.APIClient, r.APIServer, uint(holderID))
	if errors.Is(err, client_lib.ErrObjectNotFound) {
		return "", nil
	}
	if err != nil {
		return "", fmt.Errorf("failed to get kubernetes workload instance with ID %d: %w", holderID, err)
	}

	// workloads that share no namespace are not peers
	if namespaceOwnerID(holder) != namespaceOwnerID(k8sWorkloadInstance) {
		return "", nil
	}

	return *holder.Name, nil
}

// checkKubernetesWorkloadResourceInstanceCollision returns an error when another
// kubernetes workload instance in the shared namespace deployed the same object.
func checkKubernetesWorkloadResourceInstanceCollision(
	r *controller.Reconciler,
	k8sWorkloadInstance *api.KubernetesWorkloadInstance,
	kubeObject *unstructured.Unstructured,
	kubeClient dynamic.Interface,
	mapper meta.RESTMapper,
) error {
	// an object that isn't there is free to create
	live, err := kube.FindResource(kubeObject, kubeClient, mapper)
	if err != nil {
		return fmt.Errorf("failed to look for %s: %w", workloadObjectLabel(kubeObject), err)
	}
	if live == nil {
		return nil
	}

	return checkKubernetesWorkloadResourceInstanceCollisionWithLiveObject(
		r,
		k8sWorkloadInstance,
		live,
	)
}

// checkKubernetesWorkloadResourceInstanceCollisionWithLiveObject returns an error
// when another kubernetes workload instance in the shared namespace deployed the live object.
func checkKubernetesWorkloadResourceInstanceCollisionWithLiveObject(
	r *controller.Reconciler,
	k8sWorkloadInstance *api.KubernetesWorkloadInstance,
	live *unstructured.Unstructured,
) error {
	// find another kubernetes workload instance that deployed the object
	collidingKubernetesWorkloadInstanceName, err := getCollidingKubernetesWorkloadInstanceName(
		r,
		k8sWorkloadInstance,
		live,
	)
	if err != nil {
		return err
	}
	if collidingKubernetesWorkloadInstanceName == "" {
		return nil
	}

	return workload_util.SharedNamespaceError(fmt.Sprintf(
		"%s is already deployed by kubernetes workload instance %s in the same namespace - rename it in one of the kubernetes workload definitions",
		workloadObjectLabel(live),
		collidingKubernetesWorkloadInstanceName,
	))
}

// deleteKubernetesObjectUnlessColliding deletes a Kubernetes object unless another
// kubernetes workload instance in the shared namespace deployed it, or it is a
// namespace that another workload uses.
func deleteKubernetesObjectUnlessColliding(
	r *controller.Reconciler,
	k8sWorkloadInstance *api.KubernetesWorkloadInstance,
	kubeObject *unstructured.Unstructured,
	kubeClient dynamic.Interface,
	mapper meta.RESTMapper,
	log *logr.Logger,
) error {
	// an object that isn't there needs no delete
	live, err := kube.FindResource(kubeObject, kubeClient, mapper)
	if err != nil {
		return fmt.Errorf("failed to look for %s: %w", workloadObjectLabel(kubeObject), err)
	}
	if live == nil {
		return nil
	}

	// leave an object this instance was refused
	collidingKubernetesWorkloadInstanceName, err := getCollidingKubernetesWorkloadInstanceName(
		r,
		k8sWorkloadInstance,
		live,
	)
	if err != nil {
		return err
	}
	if collidingKubernetesWorkloadInstanceName != "" {
		log.Info(
			"left kubernetes resource that belongs to another workload in place",
			"resource", workloadObjectLabel(kubeObject),
			"kubernetesWorkloadInstance", collidingKubernetesWorkloadInstanceName,
		)
		return nil
	}

	// leave a namespace that another workload still uses
	if live.GetKind() == workload_util.NamespaceKind {
		used, err := workload_util.NamespaceUsedByAnotherWorkload(
			r,
			workload_util.NamespaceWorkload{
				KubernetesRuntimeInstanceID:  *k8sWorkloadInstance.KubernetesRuntimeInstanceID,
				KubernetesWorkloadInstanceID: *k8sWorkloadInstance.ID,
			},
			live.GetName(),
			kubeClient,
		)
		if err != nil {
			return fmt.Errorf("failed to check for other workloads in namespace %s: %w", live.GetName(), err)
		}
		if used {
			log.Info("left namespace that another workload uses in place", "namespace", live.GetName())
			return nil
		}
	}

	return kube.DeleteResource(kubeObject, kubeClient, mapper)
}

// deleteResourceInstances deletes a workload instance's resources from its
// cluster and from the Threeport API, last created first.
// A resource goes before the ones it was created after, which it can depend on.
func deleteResourceInstances(
	r *controller.Reconciler,
	k8sWorkloadInstance *api.KubernetesWorkloadInstance,
	resourceInstances []api.KubernetesWorkloadResourceInstance,
	kubeClient dynamic.Interface,
	mapper meta.RESTMapper,
	log *logr.Logger,
) error {
	for _, resourceInstance := range slices.Backward(resourceInstances) {
		// build kube unstructured object from json
		kubeObject := &unstructured.Unstructured{Object: map[string]interface{}{}}
		if err := kubeObject.UnmarshalJSON(*resourceInstance.JSONDefinition); err != nil {
			return fmt.Errorf("failed to unmarshal json to kubernetes unstructured object for kubernetes workload resource instance with ID %d: %w", *resourceInstance.ID, err)
		}

		// delete kube resource
		if err := deleteKubernetesObjectUnlessColliding(r, k8sWorkloadInstance, kubeObject, kubeClient, mapper, log); err != nil {
			return fmt.Errorf("failed to delete Kubernetes resource for kubernetes workload resource instance with ID %d: %w", *resourceInstance.ID, err)
		}

		// delete each kubernetes workload resource instance in threeport API
		if _, err := client.DeleteKubernetesWorkloadResourceInstance(r.APIClient, r.APIServer, *resourceInstance.ID); err != nil {
			return fmt.Errorf("failed to delete kubernetes workload resource instance with ID %d: %w", *resourceInstance.ID, err)
		}
		log.V(1).Info(
			"kubernetes workload resource instance deleted",
			"kubernetesWorkloadResourceInstanceID", *resourceInstance.ID,
		)
	}

	return nil
}
