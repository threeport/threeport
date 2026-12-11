package v0

import (
	"context"
	"fmt"

	k8serrors "k8s.io/apimachinery/pkg/api/errors"
	"k8s.io/apimachinery/pkg/api/meta"
	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"
	"k8s.io/client-go/dynamic"

	v0 "github.com/threeport/threeport/pkg/api/v0"
	kube "github.com/threeport/threeport/pkg/kube/v0"
)

// A blue-green stands up the new control plane's own objects beside the old
// ones.  A few objects every control plane on the cluster shares are updated in
// place instead, in a step the blue-green logs when it starts: their names are
// what the control planes use, so none of them is labeled for deletion.
//   - The ThreeportWorkload custom resource definition: deleting it deletes
//     every ThreeportWorkload.
//   - The threeport-control-plane storage class, which both control planes'
//     volumes are created from.
//   - The eight support services custom resource definitions, and the
//     control plane the support services operator binding names, when this
//     control plane owns the operator.  See UpdateSupportServicesInPlace.

// UpdateSharedObjectsInPlace updates the ThreeportWorkload custom resource
// definition and, on EKS, the threeport-control-plane storage class in place.
func (cpi *ControlPlaneInstaller) UpdateSharedObjectsInPlace(
	kubeClient dynamic.Interface,
	mapper *meta.RESTMapper,
) error {
	fmt.Printf(
		"Info: updating shared objects in place: custom resource definition %s, storage class %s\n",
		ThreeportWorkloadCRDName,
		ControlPlaneStorageClassName,
	)

	// update the one ThreeportWorkload definition
	definition := ThreeportWorkloadCRD()
	setManagedByLabel(definition)
	if _, err := kube.CreateOrUpdateResource(definition, kubeClient, *mapper); err != nil {
		return fmt.Errorf("failed to update custom resource definition %s in place: %w", ThreeportWorkloadCRDName, err)
	}

	return cpi.updateControlPlaneStorageClass(kubeClient)
}

// updateControlPlaneStorageClass creates or updates the storage class a
// control plane's volumes are created from on EKS.  A storage class's
// provisioner and parameters cannot be changed, so a class whose fields differ
// there is left as it is, with a warning: deleting it is not an option while
// another control plane's volumes come from it.
func (cpi *ControlPlaneInstaller) updateControlPlaneStorageClass(kubeClient dynamic.Interface) error {
	if cpi.Opts.InfraProvider != v0.KubernetesRuntimeInfraProviderEKS {
		return nil
	}

	desired := controlPlaneStorageClass()
	classes := kubeClient.Resource(storageClassGVR)
	existing, err := classes.Get(context.TODO(), ControlPlaneStorageClassName, metav1.GetOptions{})
	if k8serrors.IsNotFound(err) {
		if _, err := classes.Create(context.TODO(), desired, metav1.CreateOptions{}); err != nil && !k8serrors.IsAlreadyExists(err) {
			return fmt.Errorf("failed to create storage class %s: %w", ControlPlaneStorageClassName, err)
		}
		return nil
	}
	if err != nil {
		return fmt.Errorf("failed to get storage class %s: %w", ControlPlaneStorageClassName, err)
	}
	desired.SetResourceVersion(existing.GetResourceVersion())
	if _, err := classes.Update(context.TODO(), desired, metav1.UpdateOptions{}); err != nil {
		if k8serrors.IsInvalid(err) {
			fmt.Printf("Warning: storage class %s differs in a field that cannot be changed, so it is left as it is: %v\n", ControlPlaneStorageClassName, err)
			return nil
		}
		return fmt.Errorf("failed to update storage class %s in place: %w", ControlPlaneStorageClassName, err)
	}

	return nil
}

// UpdateSupportServicesInPlace names toName on the support services operator
// binding in place of fromName, then installs the operator, which updates its
// eight custom resource definitions in place.  It runs only for a control
// plane that owns the operator.
func UpdateSupportServicesInPlace(
	kubeClient dynamic.Interface,
	mapper *meta.RESTMapper,
	cloud string,
	fromName string,
	toName string,
) error {
	fmt.Printf(
		"Info: updating the support services operator in place: its custom resource definitions, and binding %s, which now names control plane %s\n",
		SupportServicesOperatorManagerBindingName,
		toName,
	)
	if err := RecordSupportServicesOperatorReplacement(kubeClient, mapper, fromName, toName); err != nil {
		return fmt.Errorf("failed to record the support services operator owner: %w", err)
	}
	if err := InstallThreeportSupportServicesOperator(kubeClient, mapper, cloud, RuntimeNamespace, toName); err != nil {
		return fmt.Errorf("failed to install the support services operator: %w", err)
	}

	return nil
}
