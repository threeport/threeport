package main

import (
	"context"
	"errors"
	"net/http"
	"testing"

	"github.com/stretchr/testify/require"
	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"
	"k8s.io/apimachinery/pkg/apis/meta/v1/unstructured"
	"k8s.io/apimachinery/pkg/runtime/schema"

	api "github.com/threeport/threeport/pkg/api/v0"
	client_lib "github.com/threeport/threeport/pkg/client/lib/v0"
	client "github.com/threeport/threeport/pkg/client/v0"
	kube "github.com/threeport/threeport/pkg/kube/v0"
	util "github.com/threeport/threeport/pkg/util/v0"
)

const (
	namespaceOwnerManifest = `
apiVersion: v1
kind: ConfigMap
metadata:
  name: owner
data:
  key: value
`
	namespaceJoinedManifest = `
apiVersion: v1
kind: ConfigMap
metadata:
  name: joined
data:
  key: value
`
)

// TestSharedNamespaceIntegration covers two workloads in one namespace: the
// owner can't be deleted while the other exists, and deleting the other
// leaves the namespace and the owner's resources in place.
func TestSharedNamespaceIntegration(t *testing.T) {
	// connect to the control plane and its cluster
	apiClient, endpoint, encryptionKey := threeportClient(t)
	runtime := controlPlaneRuntime(t, apiClient, endpoint)
	kubeClient, _, err := kube.GetClient(runtime, false, apiClient, endpoint, encryptionKey)
	require.NoError(t, err)

	// create the owner and, without waiting for it, the workload that joins
	owner := createNamespaceWorkload(t, apiClient, endpoint, runtime, "namespace-owner", namespaceOwnerManifest, nil)
	joined := createNamespaceWorkload(t, apiClient, endpoint, runtime, "namespace-joined", namespaceJoinedManifest, owner.ID)
	for _, instance := range []*api.KubernetesWorkloadInstance{owner, joined} {
		waitForReconciled(t, *instance.Name, func() (*bool, error) {
			stored, err := client.GetKubernetesWorkloadInstanceByID(apiClient, endpoint, *instance.ID)
			if err != nil {
				return nil, err
			}
			return stored.Reconciled, nil
		})
	}

	// the owner holds the namespace
	ownerObjects := storedObjects(t, apiClient, endpoint, owner)
	require.Len(t, ownerObjects, 2)
	require.Equal(t, "Namespace", ownerObjects[0].GetKind())
	namespace := ownerObjects[0].GetName()

	// the workload that joined holds only its own resource, in that namespace
	joinedObjects := storedObjects(t, apiClient, endpoint, joined)
	require.Len(t, joinedObjects, 1)
	require.Equal(t, namespace, joinedObjects[0].GetNamespace())
	configMaps := kubeClient.
		Resource(schema.GroupVersionResource{Version: "v1", Resource: "configmaps"}).
		Namespace(namespace)
	_, err = configMaps.Get(context.Background(), "joined", metav1.GetOptions{})
	require.NoError(t, err)

	// deleting the owner is refused while the other workload exists
	_, err = client.DeleteKubernetesWorkloadInstance(apiClient, endpoint, *owner.ID)
	require.ErrorIs(t, err, client_lib.ErrDeleteBlocked)

	// delete the workload that joined and wait for it to be gone
	_, err = client.DeleteKubernetesWorkloadInstance(apiClient, endpoint, *joined.ID)
	require.NoError(t, err)
	require.NoError(t, util.Retry(reconcileAttempts, 2, func() error {
		_, err := client.GetKubernetesWorkloadInstanceByID(apiClient, endpoint, *joined.ID)
		if errors.Is(err, client_lib.ErrObjectNotFound) {
			return nil
		}
		if err != nil {
			return err
		}
		return errors.New("workload that joined is still there")
	}))

	// the namespace is live and still holds the owner's resource
	live, err := kubeClient.
		Resource(schema.GroupVersionResource{Version: "v1", Resource: "namespaces"}).
		Get(context.Background(), namespace, metav1.GetOptions{})
	require.NoError(t, err)
	require.Nil(t, live.GetDeletionTimestamp())
	_, err = configMaps.Get(context.Background(), "owner", metav1.GetOptions{})
	require.NoError(t, err)
}

// TestSharedNamespaceHelmIntegration covers a chart deployed into the namespace
// of a kubernetes workload: the owner can't be deleted while the release
// exists, and deleting the release leaves the namespace in place.
func TestSharedNamespaceHelmIntegration(t *testing.T) {
	// connect to the control plane and its cluster
	apiClient, endpoint, encryptionKey := threeportClient(t)
	runtime := controlPlaneRuntime(t, apiClient, endpoint)
	kubeClient, _, err := kube.GetClient(runtime, false, apiClient, endpoint, encryptionKey)
	require.NoError(t, err)

	// create the owner and a definition of the chart
	owner := createNamespaceWorkload(t, apiClient, endpoint, runtime, "helm-namespace-owner", namespaceOwnerManifest, nil)
	name := "helm-namespace-joined"
	definition, err := client.CreateHelmWorkloadDefinition(apiClient, endpoint, &api.HelmWorkloadDefinition{
		Definition:   api.Definition{Name: &name},
		Repo:         util.Ptr("https://stefanprodan.github.io/podinfo"),
		Chart:        util.Ptr("podinfo"),
		ChartVersion: util.Ptr("6.9.4"),
	})
	require.NoError(t, err)
	t.Cleanup(func() {
		retryDelete(t, name+" definition", func() error {
			_, err := client.DeleteHelmWorkloadDefinition(apiClient, endpoint, *definition.ID)
			return err
		})
	})

	// deploy the chart into the owner's namespace
	joined, err := client.CreateHelmWorkloadInstance(apiClient, endpoint, &api.HelmWorkloadInstance{
		Instance:                              api.Instance{Name: &name},
		KubernetesRuntimeInstanceID:           runtime.ID,
		HelmWorkloadDefinitionID:              definition.ID,
		NamespaceKubernetesWorkloadInstanceID: owner.ID,
	})
	require.NoError(t, err)
	t.Cleanup(func() {
		retryDelete(t, name+" instance", func() error {
			_, err := client.DeleteHelmWorkloadInstance(apiClient, endpoint, *joined.ID)
			return err
		})
	})
	waitForReconciled(t, name, func() (*bool, error) {
		stored, err := client.GetHelmWorkloadInstanceByID(apiClient, endpoint, *joined.ID)
		if err != nil {
			return nil, err
		}
		return stored.Reconciled, nil
	})

	// the release is in the owner's namespace
	ownerObjects := storedObjects(t, apiClient, endpoint, owner)
	require.Equal(t, "Namespace", ownerObjects[0].GetKind())
	namespace := ownerObjects[0].GetName()
	stored, err := client.GetHelmWorkloadInstanceByID(apiClient, endpoint, *joined.ID)
	require.NoError(t, err)
	require.Equal(t, namespace, *stored.ReleaseNamespace)

	// deleting the owner is refused while the release exists
	_, err = client.DeleteKubernetesWorkloadInstance(apiClient, endpoint, *owner.ID)
	require.ErrorIs(t, err, client_lib.ErrDeleteBlocked)

	// delete the release and wait for it to be gone
	_, err = client.DeleteHelmWorkloadInstance(apiClient, endpoint, *joined.ID)
	require.NoError(t, err)
	require.NoError(t, util.Retry(reconcileAttempts, 2, func() error {
		_, err := client.GetHelmWorkloadInstanceByID(apiClient, endpoint, *joined.ID)
		if errors.Is(err, client_lib.ErrObjectNotFound) {
			return nil
		}
		if err != nil {
			return err
		}
		return errors.New("helm workload that joined is still there")
	}))

	// the namespace is live and still holds the owner's resource
	live, err := kubeClient.
		Resource(schema.GroupVersionResource{Version: "v1", Resource: "namespaces"}).
		Get(context.Background(), namespace, metav1.GetOptions{})
	require.NoError(t, err)
	require.Nil(t, live.GetDeletionTimestamp())
	_, err = kubeClient.
		Resource(schema.GroupVersionResource{Version: "v1", Resource: "configmaps"}).
		Namespace(namespace).
		Get(context.Background(), "owner", metav1.GetOptions{})
	require.NoError(t, err)
}

// createNamespaceWorkload creates a definition and an instance of it, and
// deletes both when the test ends.
func createNamespaceWorkload(
	t *testing.T,
	apiClient *http.Client,
	endpoint string,
	runtime *api.KubernetesRuntimeInstance,
	name string,
	manifest string,
	namespaceOwnerID *uint,
) *api.KubernetesWorkloadInstance {
	t.Helper()

	// create the definition
	definition, err := client.CreateKubernetesWorkloadDefinition(apiClient, endpoint, &api.KubernetesWorkloadDefinition{
		Definition:   api.Definition{Name: &name},
		YAMLDocument: &manifest,
	})
	require.NoError(t, err)
	t.Cleanup(func() {
		retryDelete(t, name+" definition", func() error {
			_, err := client.DeleteKubernetesWorkloadDefinition(apiClient, endpoint, *definition.ID)
			return err
		})
	})

	// create the instance
	instance, err := client.CreateKubernetesWorkloadInstance(apiClient, endpoint, &api.KubernetesWorkloadInstance{
		Instance:                              api.Instance{Name: &name},
		KubernetesRuntimeInstanceID:           runtime.ID,
		KubernetesWorkloadDefinitionID:        definition.ID,
		NamespaceKubernetesWorkloadInstanceID: namespaceOwnerID,
	})
	require.NoError(t, err)
	t.Cleanup(func() {
		retryDelete(t, name+" instance", func() error {
			_, err := client.DeleteKubernetesWorkloadInstance(apiClient, endpoint, *instance.ID)
			return err
		})
	})

	return instance
}

// storedObjects returns the resources stored for a workload, in the order
// they were created.
func storedObjects(
	t *testing.T,
	apiClient *http.Client,
	endpoint string,
	instance *api.KubernetesWorkloadInstance,
) []*unstructured.Unstructured {
	t.Helper()

	// decode each stored resource
	resourceInstances, err := client.GetKubernetesWorkloadResourceInstancesByID(apiClient, endpoint, *instance.ID)
	require.NoError(t, err)
	var objects []*unstructured.Unstructured
	for _, resourceInstance := range *resourceInstances {
		object := &unstructured.Unstructured{}
		require.NoError(t, object.UnmarshalJSON(*resourceInstance.JSONDefinition))
		objects = append(objects, object)
	}

	return objects
}
