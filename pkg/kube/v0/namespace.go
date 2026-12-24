package v0

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"strconv"
	"strings"

	"gorm.io/datatypes"
	kubemetav1 "k8s.io/apimachinery/pkg/apis/meta/v1"
	"k8s.io/apimachinery/pkg/apis/meta/v1/unstructured"
	"k8s.io/apimachinery/pkg/runtime/schema"
	"k8s.io/client-go/discovery"
	"k8s.io/client-go/dynamic"

	v0 "github.com/threeport/threeport/pkg/api/v0"
	util "github.com/threeport/threeport/pkg/util/v0"
)

// ErrNamespaceIncluded means resources bound for an existing namespace include
// a namespace of their own.
var ErrNamespaceIncluded = errors.New("manifests must not include a Namespace")

// SetNamespaces adds the namespace resource and namespace assignment as needed
// to an array of kubernetes workload resource instances.
func SetNamespaces(
	workloadResourceInstances *[]v0.KubernetesWorkloadResourceInstance,
	workloadInstanceName *string,
	workloadInstanceID *uint,
	discoveryClient *discovery.DiscoveryClient,
) (*[]v0.KubernetesWorkloadResourceInstance, error) {
	return SetNamespacesWith(
		workloadResourceInstances,
		workloadInstanceName,
		workloadInstanceID,
		func(jsonDef string) (bool, error) {
			return IsNamespaced(jsonDef, discoveryClient)
		},
	)
}

// SetNamespacesWith does what SetNamespaces does, asking isNamespaced rather than
// the cluster whether each resource is namespaced - for a caller that already
// knows of some resources, and must not depend on the cluster still serving
// the API version they were written in.
func SetNamespacesWith(
	workloadResourceInstances *[]v0.KubernetesWorkloadResourceInstance,
	workloadInstanceName *string,
	workloadInstanceID *uint,
	isNamespaced func(jsonDef string) (bool, error),
) (*[]v0.KubernetesWorkloadResourceInstance, error) {
	// first check to see if any namespaces are included - if so assume
	// namespaces are managed by client and do nothing
	clientManagedNS := ""
	for _, wri := range *workloadResourceInstances {
		var mapDef map[string]interface{}
		err := json.Unmarshal([]byte(*wri.JSONDefinition), &mapDef)
		if err != nil {
			return workloadResourceInstances, fmt.Errorf("failed to unmarshal json: %w", err)
		}
		if mapDef["kind"] == "Namespace" {
			metadata := mapDef["metadata"].(map[string]interface{})
			clientManagedNS = metadata["name"].(string)
			break
		}
	}

	namespace := ""
	if clientManagedNS == "" {
		// we are managing namespaces for the client - create namespace and add to
		// array of processed kubernetes workload resource instances
		namespace = managedNamespaceName(*workloadInstanceName, *workloadInstanceID)
	} else {
		namespace = clientManagedNS
	}

	processedWRIs := []v0.KubernetesWorkloadResourceInstance{}
	namespacedObjectCount := 0
	for _, wri := range *workloadResourceInstances {
		// check to see if this is a namespaced resource
		namespaced, err := isNamespaced(string(*wri.JSONDefinition))
		if err != nil {
			return &processedWRIs, fmt.Errorf("failed to determine if workload resource instance is namespaced: %w", err)
		}
		if !namespaced {
			// skip non-namespaced resources
			processedWRIs = append(processedWRIs, wri)
			continue
		}
		// an operator namespace or a gateway does not get a managed namespace
		if util.CountsTowardManagedNamespace(*wri.JSONDefinition) {
			namespacedObjectCount++
		}

		// update the resource to set the namespace
		if err := setResourceNamespace(&wri, namespace); err != nil {
			return &processedWRIs, err
		}
		processedWRIs = append(processedWRIs, wri)
	}

	// only prepend the namespace resource if there are namespaced resources that require it
	if namespacedObjectCount > 0 && clientManagedNS == "" {

		namespaceWRI, err := CreateNamespaceWorkloadResourceInstance(namespace, *workloadInstanceID)
		if err != nil {
			return nil, fmt.Errorf("failed to create new workload resource instance for namespace: %w", err)
		}

		// prepend the namespace and keep the order the resources were declared in
		processedWRIs = append([]v0.KubernetesWorkloadResourceInstance{*namespaceWRI}, processedWRIs...)
	}
	return &processedWRIs, nil
}

// PlaceInNamespace assigns every namespaced resource to a namespace that
// something else owns. It adds no namespace resource, and returns
// ErrNamespaceIncluded when the resources carry one.
func PlaceInNamespace(
	workloadResourceInstances *[]v0.KubernetesWorkloadResourceInstance,
	namespace string,
	isNamespaced func(jsonDef string) (bool, error),
) (*[]v0.KubernetesWorkloadResourceInstance, error) {
	placed := []v0.KubernetesWorkloadResourceInstance{}
	for _, wri := range *workloadResourceInstances {
		// refuse a namespace, which deleting these resources would delete
		gvk, err := getGroupVersionKindFromJSON(*wri.JSONDefinition)
		if err != nil {
			return nil, fmt.Errorf("failed to get GroupVersionKind for resource: %w", err)
		}
		if gvk.Group == "" && gvk.Kind == "Namespace" {
			return nil, ErrNamespaceIncluded
		}

		// set the namespace on a namespaced resource
		namespaced, err := isNamespaced(string(*wri.JSONDefinition))
		if err != nil {
			return nil, fmt.Errorf("failed to determine if workload resource instance is namespaced: %w", err)
		}
		if namespaced {
			if err := setResourceNamespace(&wri, namespace); err != nil {
				return nil, err
			}
		}
		placed = append(placed, wri)
	}

	return &placed, nil
}

// setResourceNamespace writes a namespace into a resource's JSON definition.
func setResourceNamespace(
	workloadResourceInstance *v0.KubernetesWorkloadResourceInstance,
	namespace string,
) error {
	// update the resource to set the namespace
	updatedJSONDef, err := util.UpdateNamespace(*workloadResourceInstance.JSONDefinition, namespace)
	if err != nil {
		return fmt.Errorf("failed to update JSON definition to set namespace: %w", err)
	}

	// convert the resource back into a gorm.io/datatypes.JSON object
	var jsonObj datatypes.JSON
	if err := json.Unmarshal(updatedJSONDef, &jsonObj); err != nil {
		return fmt.Errorf("failed to convert resource definition back into gorm JSON object type: %w", err)
	}
	workloadResourceInstance.JSONDefinition = &jsonObj

	return nil
}

// managedNamespaceName returns the namespace threeport creates for a workload
// instance. The name comes from the instance, so a retry uses the same one.
func managedNamespaceName(instanceName string, instanceID uint) string {
	// keep the instance id, and shorten the name so the label fits 63 characters
	suffix := strconv.FormatUint(uint64(instanceID), 10)
	maxName := 63 - len(suffix) - 1
	name := strings.ToLower(instanceName)
	if len(name) > maxName {
		name = strings.TrimRight(name[:maxName], "-")
	}
	return name + "-" + suffix
}

// GetManagedNamespaceNames returns the names of the namespaces created and manged
// for the user by threeport.
func GetManagedNamespaceNames(kubeClient dynamic.Interface) ([]string, error) {
	var namespaceNames []string
	gvr := schema.GroupVersionResource{
		Version:  "v1",
		Resource: "namespaces",
	}
	namespaces, err := kubeClient.Resource(gvr).List(context.TODO(), kubemetav1.ListOptions{
		LabelSelector: fmt.Sprintf("%s=%s", ThreeportManagedByLabelKey, ThreeportManagedByLabelValue),
	})
	if err != nil {
		return namespaceNames, fmt.Errorf("failed to list namespaces by label selector")
	}

	for _, ns := range namespaces.Items {
		namespaceNames = append(namespaceNames, ns.GetName())
	}

	return namespaceNames, nil
}

// IsNamespaced returns true if a provided JSON definition represents a
// namespaced resource in Kubernetes.
func IsNamespaced(
	jsonDef string,
	discoveryClient *discovery.DiscoveryClient,
) (bool, error) {
	// get the GroupVersionKind for provided JSON definition
	gvk, err := getGroupVersionKindFromJSON([]byte(jsonDef))
	if err != nil {
		return false, fmt.Errorf("failed to get GroupVersionKind for provided resource definition: %w", err)
	}

	// get the kube API resource for the resource's GVK
	apiResource, err := getAPIResource(discoveryClient, gvk)
	if err != nil {
		return false, fmt.Errorf("failed to get API resource from Kubernetes: %w", err)
	}

	return apiResource.Namespaced, nil
}

// CreateNamespaceWorkloadResourceInstance returns a kubernetes workload resource
// instance for a Kubernetes namespace resource with the desired name.
func CreateNamespaceWorkloadResourceInstance(
	namespaceName string,
	workloadInstanceID uint,
) (*v0.KubernetesWorkloadResourceInstance, error) {
	// create the namespace resource with the desired name
	namespace := &unstructured.Unstructured{
		Object: map[string]interface{}{
			"apiVersion": "v1",
			"kind":       "Namespace",
			"metadata": map[string]interface{}{
				"name": namespaceName,
			},
		},
	}
	namespaceJSON, err := namespace.MarshalJSON()
	if err != nil {
		return nil, fmt.Errorf("failed to marshal json for namespace object: %w", err)
	}

	// construct the kubernetes workload resource instance
	var JSONDef datatypes.JSON
	JSONDef = namespaceJSON
	reconciled := false
	workloadResourceInstance := v0.KubernetesWorkloadResourceInstance{
		JSONDefinition:               &JSONDef,
		KubernetesWorkloadInstanceID: &workloadInstanceID,
		Reconciled:                   &reconciled,
	}

	return &workloadResourceInstance, nil
}
