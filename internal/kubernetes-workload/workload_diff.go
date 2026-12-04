package kubernetesworkload

import (
	"errors"
	"fmt"
	"strings"

	difflib "github.com/pmezard/go-difflib/difflib"
	"gorm.io/datatypes"
	kubeerr "k8s.io/apimachinery/pkg/api/errors"
	"k8s.io/apimachinery/pkg/apis/meta/v1/unstructured"
	"sigs.k8s.io/yaml"

	v0 "github.com/threeport/threeport/pkg/api/v0"
	kube "github.com/threeport/threeport/pkg/kube/v0"
)

// compareWorkloadObjects returns a unified diff of desired against live.
// An empty result means the two objects deploy the same thing.
func compareWorkloadObjects(desired, live *unstructured.Unstructured) (string, error) {
	// render the proposed object
	desiredText, err := workloadObjectText(desired)
	if err != nil {
		return "", err
	}

	// a missing live object is an addition
	liveText := ""
	if live != nil {
		liveText, err = workloadObjectText(live)
		if err != nil {
			return "", err
		}
	}
	if desiredText == liveText {
		return "", nil
	}

	// name the two sides by the object
	text, err := difflib.GetUnifiedDiffString(difflib.UnifiedDiff{
		A:        difflib.SplitLines(liveText),
		B:        difflib.SplitLines(desiredText),
		FromFile: "live/" + workloadObjectLabel(desired),
		ToFile:   "proposed/" + workloadObjectLabel(desired),
		Context:  3,
	})
	if err != nil {
		return "", fmt.Errorf("failed to diff %s: %w", workloadObjectLabel(desired), err)
	}

	return text, nil
}

// compareLiveObjects reads each desired object and returns one diff.
// A missing live object is an addition. An empty result means applying
// the objects would change nothing.
func compareLiveObjects(
	desired []*unstructured.Unstructured,
	get func(*unstructured.Unstructured) (*unstructured.Unstructured, error),
) (string, error) {
	// compare each object to what the cluster has
	var parts []string
	for _, object := range desired {
		live, err := get(object)
		if kubeerr.IsNotFound(err) {
			live = nil
			err = nil
		}
		if err != nil {
			return "", fmt.Errorf("failed to get %s: %w", workloadObjectLabel(object), err)
		}

		text, err := compareWorkloadObjects(object, live)
		if err != nil {
			return "", err
		}
		if text != "" {
			parts = append(parts, text)
		}
	}

	return strings.Join(parts, "\n"), nil
}

// workloadObjectText renders an object without the fields the cluster writes.
func workloadObjectText(object *unstructured.Unstructured) (string, error) {
	// copy so the caller's object stays intact
	comparable := object.DeepCopy()
	unstructured.RemoveNestedField(comparable.Object, "status")
	unstructured.RemoveNestedField(comparable.Object, "metadata", "resourceVersion")
	unstructured.RemoveNestedField(comparable.Object, "metadata", "uid")
	unstructured.RemoveNestedField(comparable.Object, "metadata", "generation")
	unstructured.RemoveNestedField(comparable.Object, "metadata", "creationTimestamp")
	unstructured.RemoveNestedField(comparable.Object, "metadata", "managedFields")
	annotations, _, _ := unstructured.NestedStringMap(comparable.Object, "metadata", "annotations")
	delete(annotations, "kubectl.kubernetes.io/last-applied-configuration")
	if len(annotations) == 0 {
		unstructured.RemoveNestedField(comparable.Object, "metadata", "annotations")
	} else if err := unstructured.SetNestedStringMap(comparable.Object, annotations, "metadata", "annotations"); err != nil {
		return "", fmt.Errorf("failed to set annotations on %s: %w", workloadObjectLabel(object), err)
	}

	// yaml keeps a stable key order
	text, err := yaml.Marshal(comparable.Object)
	if err != nil {
		return "", fmt.Errorf("failed to marshal %s: %w", workloadObjectLabel(object), err)
	}

	return string(text), nil
}

// workloadObjectLabel returns kind, namespace, and name for one object.
func workloadObjectLabel(object *unstructured.Unstructured) string {
	// cluster-scoped objects have no namespace
	namespace := object.GetNamespace()
	if namespace == "" {
		return object.GetKind() + "/" + object.GetName()
	}

	return object.GetKind() + "/" + namespace + "/" + object.GetName()
}

// proposedWorkloadObjects builds the objects a workload diff compares to the cluster.
// It applies an instance overlay for the comparison and does not store that result.
func proposedWorkloadObjects(
	yamlDocument *string,
	workloadInstance *v0.KubernetesWorkloadInstance,
	workloadDefinition *v0.KubernetesWorkloadDefinition,
	stored []v0.KubernetesWorkloadResourceInstance,
	isNamespaced func(string) (bool, error),
) ([]*unstructured.Unstructured, error) {
	// build the proposed resources
	resourceInstances, err := proposedResourceInstances(yamlDocument, workloadInstance, stored)
	if err != nil {
		return nil, err
	}

	// compare a document that names no instance as written
	if workloadInstance == nil {
		return unstructuredObjects(resourceInstances)
	}
	if workloadDefinition == nil {
		return nil, errors.New("workload definition must be set")
	}
	if isNamespaced == nil {
		return nil, errors.New("namespaced check must be set")
	}

	// place and label the resources the way a deploy would
	placed, err := kube.SetNamespacesWith(
		&resourceInstances,
		workloadInstance.Name,
		workloadInstance.ID,
		isNamespaced,
	)
	if err != nil {
		return nil, fmt.Errorf("failed to set namespaces on proposed objects: %w", err)
	}
	var objects []*unstructured.Unstructured
	for _, resourceInstance := range *placed {
		object, err := labelledKubeObject(
			&resourceInstance,
			workloadDefinition,
			workloadInstance,
		)
		if err != nil {
			return nil, err
		}
		objects = append(objects, object)
	}

	return objects, nil
}

// proposedResourceInstances returns the resources a diff compares.
// A document is the proposed set, and an overlay renders onto that document.
func proposedResourceInstances(
	yamlDocument *string,
	workloadInstance *v0.KubernetesWorkloadInstance,
	stored []v0.KubernetesWorkloadResourceInstance,
) ([]v0.KubernetesWorkloadResourceInstance, error) {
	// use the stored resources when the diff names no document
	if yamlDocument == nil {
		return stored, nil
	}

	// render an overlay onto the document and do not store the result
	var objects [][]byte
	var err error
	if workloadInstance != nil && workloadInstance.KustomizeOverlay != nil {
		objects, err = kube.RenderKustomizeOverlay(*yamlDocument, *workloadInstance.KustomizeOverlay)
	} else {
		objects, err = kube.GetJsonResourcesFromYamlDoc(*yamlDocument)
	}
	if err != nil {
		return nil, fmt.Errorf("failed to read proposed manifests: %w", err)
	}

	return resourceInstancesFromJSON(objects), nil
}

// resourceInstancesFromJSON wraps decoded manifests as resource instances.
func resourceInstancesFromJSON(objects [][]byte) []v0.KubernetesWorkloadResourceInstance {
	// skip an empty document
	var resourceInstances []v0.KubernetesWorkloadResourceInstance
	for _, object := range objects {
		if len(object) == 0 || string(object) == "null" || string(object) == "{}" {
			continue
		}
		jsonDefinition := datatypes.JSON(append([]byte(nil), object...))
		resourceInstances = append(resourceInstances, v0.KubernetesWorkloadResourceInstance{
			JSONDefinition: &jsonDefinition,
		})
	}

	return resourceInstances
}

// unstructuredObjects decodes resource instances and adds no labels.
func unstructuredObjects(
	resourceInstances []v0.KubernetesWorkloadResourceInstance,
) ([]*unstructured.Unstructured, error) {
	// decode each manifest
	var objects []*unstructured.Unstructured
	for _, resourceInstance := range resourceInstances {
		if resourceInstance.JSONDefinition == nil {
			continue
		}
		object := &unstructured.Unstructured{}
		if err := object.UnmarshalJSON(*resourceInstance.JSONDefinition); err != nil {
			return nil, fmt.Errorf("failed to unmarshal workload object: %w", err)
		}
		objects = append(objects, object)
	}

	return objects, nil
}
