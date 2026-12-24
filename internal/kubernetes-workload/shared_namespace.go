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
	util "github.com/threeport/threeport/pkg/util/v0"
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

// getCollidingWorkloadInstance returns the kind and name of another workload
// instance in the same namespace that deployed the live object, or "".
// For an instance that joined a namespace, it also describes an object that no
// workload instance deployed.
func getCollidingWorkloadInstance(
	r *controller.Reconciler,
	k8sWorkloadInstance *api.KubernetesWorkloadInstance,
	live *unstructured.Unstructured,
) (string, error) {
	// check for a helm workload instance
	collidingHelmWorkloadInstanceName, err := getCollidingHelmWorkloadInstanceName(
		r,
		k8sWorkloadInstance,
		live,
	)
	if err != nil {
		return "", err
	}
	if collidingHelmWorkloadInstanceName != "" {
		return "helm workload instance " + collidingHelmWorkloadInstanceName, nil
	}

	// an instance that joined a namespace takes over no object that threeport
	// did not deploy, since deleting the instance would delete the object
	_, deployedByKubernetesWorkload := live.GetLabels()[agent.KubernetesWorkloadInstanceLabelKey]
	_, deployedByHelmWorkload := live.GetLabels()[agent.HelmWorkloadInstanceLabelKey]
	if k8sWorkloadInstance.NamespaceKubernetesWorkloadInstanceID != nil &&
		!deployedByKubernetesWorkload &&
		!deployedByHelmWorkload {
		return "something other than Threeport", nil
	}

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

	// an object outside any namespace collides between workloads that share one
	if live.GetNamespace() == "" &&
		namespaceOwnerID(holder) != namespaceOwnerID(k8sWorkloadInstance) {
		return "", nil
	}

	return "kubernetes workload instance " + *holder.Name, nil
}

// getCollidingHelmWorkloadInstanceName returns the name of the helm workload
// instance that released the live object, or "" when the object is free to use.
func getCollidingHelmWorkloadInstanceName(
	r *controller.Reconciler,
	k8sWorkloadInstance *api.KubernetesWorkloadInstance,
	live *unstructured.Unstructured,
) (string, error) {
	// read which instance the live object is labelled for
	helmWorkloadInstanceID, err := strconv.ParseUint(live.GetLabels()[agent.HelmWorkloadInstanceLabelKey], 10, 64)
	if err != nil {
		return "", nil
	}

	// a label left by an instance that is gone holds nothing
	helmWorkloadInstance, err := client.GetHelmWorkloadInstanceByID(r.APIClient, r.APIServer, uint(helmWorkloadInstanceID))
	if errors.Is(err, client_lib.ErrObjectNotFound) {
		return "", nil
	}
	if err != nil {
		return "", fmt.Errorf("failed to get helm workload instance with ID %d: %w", helmWorkloadInstanceID, err)
	}

	// an object outside any namespace collides between workloads that share one
	if live.GetNamespace() == "" {
		if util.Deref(helmWorkloadInstance.NamespaceKubernetesWorkloadInstanceID) != namespaceOwnerID(k8sWorkloadInstance) {
			return "", nil
		}
		return *helmWorkloadInstance.Name, nil
	}

	// an object outside the release namespace was not put there by the release
	releaseNamespace, err := workload_util.InstalledReleaseNamespace(r, helmWorkloadInstance)
	if err != nil {
		return "", fmt.Errorf("failed to get release namespace of helm workload instance with ID %d: %w", helmWorkloadInstanceID, err)
	}
	if releaseNamespace != live.GetNamespace() {
		return "", nil
	}

	return *helmWorkloadInstance.Name, nil
}

// checkKubernetesWorkloadResourceInstanceCollision returns an error when another
// workload instance in the same namespace deployed the same object.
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
// when another workload instance in the same namespace deployed the live object.
func checkKubernetesWorkloadResourceInstanceCollisionWithLiveObject(
	r *controller.Reconciler,
	k8sWorkloadInstance *api.KubernetesWorkloadInstance,
	live *unstructured.Unstructured,
) error {
	// find another workload instance that deployed the object
	collidingWorkloadInstance, err := getCollidingWorkloadInstance(
		r,
		k8sWorkloadInstance,
		live,
	)
	if err != nil {
		return err
	}
	if collidingWorkloadInstance == "" {
		return nil
	}

	return workload_util.SharedNamespaceError(fmt.Sprintf(
		"%s is already deployed by %s in the same namespace - rename it in the workload definition",
		workloadObjectLabel(live),
		collidingWorkloadInstance,
	))
}

// deleteKubernetesObjectUnlessColliding deletes a Kubernetes object unless another
// workload instance in the same namespace deployed it, or it is a namespace that
// another workload uses.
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
	collidingWorkloadInstance, err := getCollidingWorkloadInstance(
		r,
		k8sWorkloadInstance,
		live,
	)
	if err != nil {
		return err
	}
	if collidingWorkloadInstance != "" {
		log.Info(
			"left kubernetes resource that belongs to another workload in place",
			"resource", workloadObjectLabel(kubeObject),
			"workloadInstance", collidingWorkloadInstance,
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
