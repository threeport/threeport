package v0

import (
	"context"
	"testing"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
	k8serrors "k8s.io/apimachinery/pkg/api/errors"
	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"
	"k8s.io/apimachinery/pkg/apis/meta/v1/unstructured"
	"k8s.io/apimachinery/pkg/runtime"
	"k8s.io/apimachinery/pkg/runtime/schema"
	dynamicfake "k8s.io/client-go/dynamic/fake"
	k8stesting "k8s.io/client-go/testing"

	v0 "github.com/threeport/threeport/pkg/api/v0"
)

// customResourceDefinitionGVR is the apiextensions v1 custom resource definitions resource.
var customResourceDefinitionGVR = schema.GroupVersionResource{Group: "apiextensions.k8s.io", Version: "v1", Resource: "customresourcedefinitions"}

// TestTheSharedObjectsAreUpdatedInPlace covers the in-place step of a
// blue-green: the one ThreeportWorkload definition an older control plane
// installed takes this control plane's schema, keeps its name, and is not
// labeled for deletion, and on EKS the one threeport-control-plane storage
// class is created or updated.
func TestTheSharedObjectsAreUpdatedInPlace(t *testing.T) {
	older := &unstructured.Unstructured{Object: map[string]interface{}{
		"apiVersion": "apiextensions.k8s.io/v1",
		"kind":       "CustomResourceDefinition",
		"metadata":   map[string]interface{}{"name": ThreeportWorkloadCRDName},
		"spec":       map[string]interface{}{"group": "control-plane.threeport.io"},
	}}
	kubeClient := clusterObjectsClient(older)
	mapper := testComponentMapper()
	cpi := controlPlaneTestInstaller("green")
	cpi.Opts.InfraProvider = v0.KubernetesRuntimeInfraProviderEKS
	require.NoError(t, cpi.UpdateSharedObjectsInPlace(kubeClient, &mapper))

	// assert the definition carries the schema and no control plane label
	definition, err := kubeClient.Resource(customResourceDefinitionGVR).Get(context.Background(), ThreeportWorkloadCRDName, metav1.GetOptions{})
	require.NoError(t, err)
	versions, found, err := unstructured.NestedSlice(definition.Object, "spec", "versions")
	require.NoError(t, err)
	require.True(t, found)
	assert.NotEmpty(t, versions)
	assert.Empty(t, definition.GetLabels()[LabelControlPlane])

	// assert the storage class was created, and a second step updates it
	class, err := kubeClient.Resource(storageClassGVR).Get(context.Background(), ControlPlaneStorageClassName, metav1.GetOptions{})
	require.NoError(t, err)
	assert.Empty(t, class.GetLabels()[LabelControlPlane])
	require.NoError(t, cpi.UpdateSharedObjectsInPlace(kubeClient, &mapper))
	updates := 0
	for _, action := range kubeClient.Actions() {
		if action.GetVerb() == "update" && action.GetResource().Resource == "storageclasses" {
			updates++
		}
	}
	assert.Equal(t, 1, updates)

	// assert a class whose fixed fields differ is left with a warning
	kubeClient.PrependReactor("update", "storageclasses", func(k8stesting.Action) (bool, runtime.Object, error) {
		return true, nil, k8serrors.NewInvalid(schema.GroupKind{Group: "storage.k8s.io", Kind: "StorageClass"}, ControlPlaneStorageClassName, nil)
	})
	require.NoError(t, cpi.UpdateSharedObjectsInPlace(kubeClient, &mapper))

	// assert a cluster other than EKS gets no storage class
	other := clusterObjectsClient()
	cpi.Opts.InfraProvider = v0.KubernetesRuntimeInfraProviderKind
	require.NoError(t, cpi.UpdateSharedObjectsInPlace(other, &mapper))
	_, err = other.Resource(storageClassGVR).Get(context.Background(), ControlPlaneStorageClassName, metav1.GetOptions{})
	assert.True(t, k8serrors.IsNotFound(err))
}

// TestTheSupportServicesOperatorIsHandedOverInPlace covers the in-place step
// of a control plane that owns the support services operator: the operator
// binding names the new control plane, so the cleanup of the old one leaves
// it, and the operator's definitions take the manifest's schema.
func TestTheSupportServicesOperatorIsHandedOverInPlace(t *testing.T) {
	objects, err := supportServicesOperatorObjects(RuntimeNamespace)
	require.NoError(t, err)
	mapper := manifestMapper(objects)
	older := &unstructured.Unstructured{Object: map[string]interface{}{
		"apiVersion": "apiextensions.k8s.io/v1",
		"kind":       "CustomResourceDefinition",
		"metadata":   map[string]interface{}{"name": "supportservices.setup.addons.nukleros.io"},
		"spec":       map[string]interface{}{"group": "setup.addons.nukleros.io"},
	}}
	kubeClient := dynamicfake.NewSimpleDynamicClient(runtime.NewScheme(), older, managerBinding("blue", "kept"))
	require.NoError(t, UpdateSupportServicesInPlace(kubeClient, mapper, SupportServicesCloudLocal, "blue", "green"))

	owner, found, err := SupportServicesOperatorOwner(kubeClient, mapper)
	require.NoError(t, err)
	require.True(t, found)
	assert.Equal(t, "green", owner)
	definition, err := kubeClient.Resource(customResourceDefinitionGVR).Get(context.Background(), "supportservices.setup.addons.nukleros.io", metav1.GetOptions{})
	require.NoError(t, err)
	versions, _, err := unstructured.NestedSlice(definition.Object, "spec", "versions")
	require.NoError(t, err)
	assert.NotEmpty(t, versions)
}
