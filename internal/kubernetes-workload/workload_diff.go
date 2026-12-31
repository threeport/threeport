package kubernetesworkload

import (
	"errors"
	"fmt"
	"strings"

	difflib "github.com/pmezard/go-difflib/difflib"
	"gorm.io/datatypes"
	corev1 "k8s.io/api/core/v1"
	kubeerr "k8s.io/apimachinery/pkg/api/errors"
	"k8s.io/apimachinery/pkg/api/meta"
	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"
	"k8s.io/apimachinery/pkg/apis/meta/v1/unstructured"
	"k8s.io/apimachinery/pkg/runtime/schema"
	"sigs.k8s.io/yaml"

	workload_util "github.com/threeport/threeport/internal/kubernetes-workload/util"
	api "github.com/threeport/threeport/pkg/api/v0"
	kube "github.com/threeport/threeport/pkg/kube/v0"
)

const (
	// redactedSecret is the text of a secret value that is equal on both sides.
	redactedSecret = "redacted"

	// redactedSecretChanged is the text of a proposed secret value that differs from the live value.
	redactedSecretChanged = "redacted (changed)"

	// customResourceDefinitionKind is the kind a manifest uses to introduce a custom resource.
	customResourceDefinitionKind = "CustomResourceDefinition"
)

// compareWorkloadObjects returns a unified diff of one proposed object against its live object.
// A nil proposed object is a deletion, and an empty result means both objects deploy the same thing.
func compareWorkloadObjects(desired, live *unstructured.Unstructured) (string, error) {
	// copy so the caller's objects stay intact
	if desired != nil {
		desired = desired.DeepCopy()
	}
	if live != nil {
		live = live.DeepCopy()
	}
	if err := redactSecrets(desired, live); err != nil {
		return "", err
	}

	// render each side. a missing side is an addition or a deletion
	desiredText := ""
	var err error
	if desired != nil {
		desiredText, err = workloadObjectText(desired)
		if err != nil {
			return "", err
		}
	}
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

	// name the two sides by whichever object is present
	labeled := desired
	if labeled == nil {
		labeled = live
	}
	label := workloadObjectLabel(labeled)
	text, err := difflib.GetUnifiedDiffString(difflib.UnifiedDiff{
		A:        difflib.SplitLines(liveText),
		B:        difflib.SplitLines(desiredText),
		FromFile: "live/" + label,
		ToFile:   "proposed/" + label,
		Context:  3,
	})
	if err != nil {
		return "", fmt.Errorf("failed to diff %s: %w", label, err)
	}

	return text, nil
}

// compareLiveObjects returns the diff of each proposed object against the cluster.
// A preview, when set, supplies that object after the apiserver adds its defaults.
func compareLiveObjects(
	desired []*unstructured.Unstructured,
	get func(*unstructured.Unstructured) (*unstructured.Unstructured, error),
	preview func(*unstructured.Unstructured) (*unstructured.Unstructured, error),
) (string, error) {
	// record each namespace this proposal creates
	namespaces := map[string]struct{}{}
	for _, object := range desired {
		if object.GetKind() != workload_util.NamespaceKind || object.GetName() == "" {
			continue
		}
		namespaces[object.GetName()] = struct{}{}
	}

	// record each custom resource kind this proposal defines
	kinds := proposedCustomResourceKinds(desired)

	// compare each object to what the cluster has
	var parts []string
	for _, object := range desired {
		proposed := object
		if preview != nil {
			var err error
			proposed, err = preview(object)
			// compare an object whose namespace this proposal also creates
			if err != nil && proposedNamespaceMissing(err, object.GetNamespace()) {
				if _, found := namespaces[object.GetNamespace()]; found {
					proposed = object
					err = nil
				}
			}
			// compare a custom resource whose definition this proposal also creates
			if err != nil && proposedKindMissing(err, object, kinds) {
				proposed = object
				err = nil
			}
			if err != nil {
				return "", err
			}
			if proposed == nil {
				return "", fmt.Errorf("failed to preview %s", workloadObjectLabel(object))
			}
		}
		live, err := get(object)
		if kubeerr.IsNotFound(err) || proposedKindMissing(err, object, kinds) {
			live, err = nil, nil
		}
		if err != nil {
			return "", fmt.Errorf("failed to get %s: %w", workloadObjectLabel(object), err)
		}
		text, err := compareWorkloadObjects(proposed, live)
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
	// copy the object, then clear the fields the cluster writes
	comparable := object.DeepCopy()
	delete(comparable.Object, "status")
	comparable.SetResourceVersion("")
	comparable.SetUID("")
	comparable.SetGeneration(0)
	comparable.SetCreationTimestamp(metav1.Time{})
	comparable.SetManagedFields(nil)

	// drop the annotation kubectl writes, and drop annotations when that was the last one
	annotations := comparable.GetAnnotations()
	delete(annotations, corev1.LastAppliedConfigAnnotation)
	if len(annotations) == 0 {
		annotations = nil
	}
	comparable.SetAnnotations(annotations)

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
// An empty shared namespace places the objects in the instance's own namespace.
func proposedWorkloadObjects(
	yamlDocument *string,
	workloadInstance *api.KubernetesWorkloadInstance,
	workloadDefinition *api.KubernetesWorkloadDefinition,
	stored []api.KubernetesWorkloadResourceInstance,
	shared string,
	isNamespaced func(string) (bool, error),
) ([]*unstructured.Unstructured, error) {
	// build the proposed resources
	resourceInstances, err := proposedResourceInstances(yamlDocument, workloadInstance, stored)
	if err != nil {
		return nil, err
	}

	// the instance selects the live workload
	if workloadInstance == nil {
		return nil, errWorkloadInstanceUnset
	}
	if workloadDefinition == nil {
		return nil, errors.New("workload definition must be set")
	}
	if isNamespaced == nil {
		return nil, errors.New("namespaced check must be set")
	}

	// a kind this proposal defines can't be asked of the cluster, which doesn't serve it yet
	isNamespaced = proposedNamespacing(resourceInstances, isNamespaced)

	// place and label the resources the way a deploy would
	placed, err := placeResources(workloadInstance, &resourceInstances, shared, isNamespaced)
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

// proposedNamespacing returns the check that places the proposed resources.
// A resource of a kind that a custom resource definition in the proposal introduces
// is placed by that definition's scope, since the cluster doesn't serve the kind
// until the proposal is applied and discovery would fail.  Every other resource is
// left to isNamespaced.
func proposedNamespacing(
	resourceInstances []api.KubernetesWorkloadResourceInstance,
	isNamespaced func(string) (bool, error),
) func(string) (bool, error) {
	// read the scope each proposed definition gives its kind
	var definitions []*unstructured.Unstructured
	for _, resourceInstance := range resourceInstances {
		if resourceInstance.JSONDefinition == nil {
			continue
		}
		object := &unstructured.Unstructured{}
		if err := object.UnmarshalJSON(*resourceInstance.JSONDefinition); err != nil {
			// the placement reports a resource it can't read
			continue
		}
		definitions = append(definitions, object)
	}
	scopes := proposedCustomResourceScopes(definitions)
	if len(scopes) == 0 {
		return isNamespaced
	}

	return func(jsonDef string) (bool, error) {
		object := &unstructured.Unstructured{}
		if err := object.UnmarshalJSON([]byte(jsonDef)); err == nil {
			if namespaced, found := scopes[object.GroupVersionKind().GroupKind()]; found {
				return namespaced, nil
			}
		}

		return isNamespaced(jsonDef)
	}
}

// proposedResourceInstances returns the resources a diff compares.
// A document is the proposed set, and an overlay renders onto that document.
func proposedResourceInstances(
	yamlDocument *string,
	workloadInstance *api.KubernetesWorkloadInstance,
	stored []api.KubernetesWorkloadResourceInstance,
) ([]api.KubernetesWorkloadResourceInstance, error) {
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
func resourceInstancesFromJSON(objects [][]byte) []api.KubernetesWorkloadResourceInstance {
	// skip an empty document
	var resourceInstances []api.KubernetesWorkloadResourceInstance
	for _, object := range objects {
		if len(object) == 0 || string(object) == "null" || string(object) == "{}" {
			continue
		}
		jsonDefinition := datatypes.JSON(append([]byte(nil), object...))
		resourceInstances = append(resourceInstances, api.KubernetesWorkloadResourceInstance{
			JSONDefinition: &jsonDefinition,
		})
	}

	return resourceInstances
}

// redactSecrets hides secret values on both objects.
// Equal values stay equal, and a value that differs is marked changed.
func redactSecrets(proposed, live *unstructured.Unstructured) error {
	// hide data and stringData
	for _, field := range []string{"data", "stringData"} {
		if err := redactSecretField(proposed, live, field); err != nil {
			return err
		}
	}

	return nil
}

// redactSecretField hides one secret field on both objects.
func redactSecretField(proposed, live *unstructured.Unstructured, field string) error {
	// read the field from each secret
	proposedValues, proposedFound := secretField(proposed, field)
	liveValues, liveFound := secretField(live, field)
	if !proposedFound && !liveFound {
		return nil
	}

	// mark each key equal, changed, or present on one side
	keys := map[string]struct{}{}
	for key := range proposedValues {
		keys[key] = struct{}{}
	}
	for key := range liveValues {
		keys[key] = struct{}{}
	}
	for key := range keys {
		proposedValue, proposedHas := proposedValues[key]
		liveValue, liveHas := liveValues[key]
		switch {
		case proposedHas && liveHas && proposedValue == liveValue:
			proposedValues[key] = redactedSecret
			liveValues[key] = redactedSecret
		case proposedHas && liveHas:
			liveValues[key] = redactedSecret
			proposedValues[key] = redactedSecretChanged
		case proposedHas:
			proposedValues[key] = redactedSecret
		default:
			liveValues[key] = redactedSecret
		}
	}

	// write the marked values back
	if proposedFound {
		if err := setSecretField(proposed, field, proposedValues); err != nil {
			return err
		}
	}
	if liveFound {
		if err := setSecretField(live, field, liveValues); err != nil {
			return err
		}
	}

	return nil
}

// secretField returns one field of a secret.
// An object of another kind and a missing field return no values.
func secretField(object *unstructured.Unstructured, field string) (map[string]string, bool) {
	// ignore an object that is not a secret
	if object == nil || object.GetKind() != "Secret" {
		return nil, false
	}
	raw, found, err := unstructured.NestedMap(object.Object, field)
	if err != nil || !found {
		return nil, false
	}

	// keep string values
	values := make(map[string]string, len(raw))
	for key, value := range raw {
		text, ok := value.(string)
		if !ok {
			continue
		}
		values[key] = text
	}

	return values, true
}

// setSecretField writes one secret field.
func setSecretField(object *unstructured.Unstructured, field string, values map[string]string) error {
	// write the field
	if err := unstructured.SetNestedStringMap(object.Object, values, field); err != nil {
		return fmt.Errorf("failed to set %s on %s: %w", field, workloadObjectLabel(object), err)
	}

	return nil
}

// compareRemovedObjects returns a deletion diff for each object still in the cluster.
func compareRemovedObjects(
	removed []*unstructured.Unstructured,
	get func(*unstructured.Unstructured) (*unstructured.Unstructured, error),
) (string, error) {
	// compare each removed object to the live one
	var parts []string
	for _, object := range removed {
		live, err := get(object)
		if kubeerr.IsNotFound(err) {
			continue
		}
		if err != nil {
			return "", fmt.Errorf("failed to get %s: %w", workloadObjectLabel(object), err)
		}
		if live == nil {
			continue
		}
		text, err := compareWorkloadObjects(nil, live)
		if err != nil {
			return "", err
		}
		if text != "" {
			parts = append(parts, text)
		}
	}

	return strings.Join(parts, "\n"), nil
}

// removedWorkloadObjects returns stored objects a definition update would delete.
// A resource the definition does not declare, and a namespace, stay.
func removedWorkloadObjects(
	proposed []*unstructured.Unstructured,
	declared []api.KubernetesWorkloadResourceInstance,
	stored []api.KubernetesWorkloadResourceInstance,
) ([]*unstructured.Unstructured, error) {
	// index the proposal and the resources the definition declares
	proposedKeys := map[string]struct{}{}
	for _, object := range proposed {
		key, err := workloadResourceKey(object)
		if err != nil {
			return nil, err
		}
		if key == "" {
			continue
		}
		proposedKeys[key] = struct{}{}
	}
	declaredKeys := map[string]struct{}{}
	for _, resourceInstance := range declared {
		if resourceInstance.JSONDefinition == nil {
			continue
		}
		key, isResource, err := instanceResourceKey(*resourceInstance.JSONDefinition)
		if err != nil {
			return nil, fmt.Errorf("failed to identify declared workload object: %w", err)
		}
		if !isResource {
			continue
		}
		declaredKeys[key] = struct{}{}
	}

	// keep a declared object the proposal drops
	var removed []*unstructured.Unstructured
	for _, resourceInstance := range stored {
		if resourceInstance.JSONDefinition == nil || resourceInstance.ScheduledForDeletion != nil {
			continue
		}
		key, isResource, err := instanceResourceKey(*resourceInstance.JSONDefinition)
		if err != nil {
			return nil, fmt.Errorf("failed to identify stored workload object: %w", err)
		}
		if !isResource {
			continue
		}
		if _, found := declaredKeys[key]; !found {
			continue
		}
		if _, found := proposedKeys[key]; found {
			continue
		}
		object := &unstructured.Unstructured{}
		if err := object.UnmarshalJSON(*resourceInstance.JSONDefinition); err != nil {
			return nil, fmt.Errorf("failed to unmarshal stored workload object: %w", err)
		}
		if object.GetKind() == workload_util.NamespaceKind {
			continue
		}
		removed = append(removed, object)
	}

	return removed, nil
}

// workloadResourceKey returns the group, kind, and name an instance matches on.
func workloadResourceKey(object *unstructured.Unstructured) (string, error) {
	// marshal so the key matches a stored resource
	encoded, err := object.MarshalJSON()
	if err != nil {
		return "", fmt.Errorf("failed to marshal %s: %w", workloadObjectLabel(object), err)
	}
	key, isResource, err := instanceResourceKey(encoded)
	if err != nil {
		return "", err
	}
	if !isResource {
		return "", nil
	}

	return key, nil
}

// proposedCustomResourceKinds returns the versions each custom resource definition in the proposal serves.
func proposedCustomResourceKinds(desired []*unstructured.Unstructured) map[schema.GroupKind]map[string]struct{} {
	// collect a definition's group, kind, and versions
	kinds := map[schema.GroupKind]map[string]struct{}{}
	for _, object := range desired {
		groupKind, defined := definedGroupKind(object)
		if !defined {
			continue
		}
		rawVersions, found, err := unstructured.NestedSlice(object.Object, "spec", "versions")
		if err != nil || !found {
			continue
		}
		versions := map[string]struct{}{}
		for _, raw := range rawVersions {
			entry, ok := raw.(map[string]interface{})
			if !ok {
				continue
			}
			// keep a version the definition serves
			name, _, _ := unstructured.NestedString(entry, "name")
			served, servedFound, err := unstructured.NestedBool(entry, "served")
			if name == "" || err != nil || !servedFound || !served {
				continue
			}
			versions[name] = struct{}{}
		}
		if len(versions) == 0 {
			continue
		}
		kinds[groupKind] = versions
	}

	return kinds
}

// definedGroupKind returns the group and kind a custom resource definition introduces.
// It reports false for any other object, and for a definition that doesn't name both.
func definedGroupKind(object *unstructured.Unstructured) (schema.GroupKind, bool) {
	// only a definition introduces a kind
	if object.GetKind() != customResourceDefinitionKind {
		return schema.GroupKind{}, false
	}
	group, groupFound, err := unstructured.NestedString(object.Object, "spec", "group")
	kind, kindFound, kindErr := unstructured.NestedString(object.Object, "spec", "names", "kind")
	if err != nil || kindErr != nil || !groupFound || !kindFound || group == "" || kind == "" {
		return schema.GroupKind{}, false
	}

	return schema.GroupKind{Group: group, Kind: kind}, true
}

// proposedCustomResourceScopes returns whether each kind a custom resource definition in the proposal
// introduces is namespaced.  A definition without a valid scope is left out, so the
// cluster is asked about its kind.
func proposedCustomResourceScopes(desired []*unstructured.Unstructured) map[schema.GroupKind]bool {
	scopes := map[schema.GroupKind]bool{}
	for _, object := range desired {
		groupKind, defined := definedGroupKind(object)
		if !defined {
			continue
		}
		scope, _, _ := unstructured.NestedString(object.Object, "spec", "scope")
		switch scope {
		case "Namespaced":
			scopes[groupKind] = true
		case "Cluster":
			scopes[groupKind] = false
		}
	}

	return scopes
}

// proposedKindMissing reports whether the cluster has no match for a kind this proposal defines.
// The definition has to serve the object's group, kind, and version.
func proposedKindMissing(
	err error,
	object *unstructured.Unstructured,
	kinds map[schema.GroupKind]map[string]struct{},
) bool {
	// a mapped kind is not this case
	if err == nil || object == nil || !meta.IsNoMatchError(err) {
		return false
	}

	// the definition has to serve this group, kind, and version
	gvk := object.GroupVersionKind()
	versions, found := kinds[gvk.GroupKind()]
	if !found {
		return false
	}
	_, found = versions[gvk.Version]

	return found
}

// proposedNamespaceMissing reports whether the apiserver has no namespace of that name.
func proposedNamespaceMissing(err error, namespace string) bool {
	// an empty namespace is cluster-scoped
	if namespace == "" || err == nil || !kubeerr.IsNotFound(err) {
		return false
	}

	return strings.Contains(err.Error(), fmt.Sprintf("namespaces %q not found", namespace))
}

var (
	errBaselineWorkloadDefinitionUnset = errors.New("baseline workload definition must be set")
	errWorkloadInstanceUnset           = errors.New("workload instance must be set")
)

// baselineWorkloadDefinitionID returns the definition id stored on the instance.
// A missing instance is rejected, and so is an instance with no definition.
func baselineWorkloadDefinitionID(instance *api.KubernetesWorkloadInstance) (uint, error) {
	// require the instance that selects the workload
	if instance == nil {
		return 0, errWorkloadInstanceUnset
	}

	// the instance records the definition it was deployed from
	if instance.KubernetesWorkloadDefinitionID == nil {
		return 0, errBaselineWorkloadDefinitionUnset
	}

	return *instance.KubernetesWorkloadDefinitionID, nil
}
