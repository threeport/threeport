package kubernetesworkload

import (
	"fmt"
	"strings"
	"testing"

	"github.com/stretchr/testify/require"
	"gorm.io/datatypes"
	corev1 "k8s.io/api/core/v1"
	kubeerr "k8s.io/apimachinery/pkg/api/errors"
	"k8s.io/apimachinery/pkg/api/meta"
	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"
	"k8s.io/apimachinery/pkg/apis/meta/v1/unstructured"
	"k8s.io/apimachinery/pkg/runtime"
	"k8s.io/apimachinery/pkg/runtime/schema"
	fakedynamic "k8s.io/client-go/dynamic/fake"
	kubetesting "k8s.io/client-go/testing"

	"github.com/threeport/threeport/internal/agent"
	workload_util "github.com/threeport/threeport/internal/kubernetes-workload/util"
	api "github.com/threeport/threeport/pkg/api/v0"
	util "github.com/threeport/threeport/pkg/util/v0"
)

// configMap returns a ConfigMap whose data value is the only content that varies.
func configMap(value string) *unstructured.Unstructured {
	return &unstructured.Unstructured{Object: map[string]interface{}{
		"apiVersion": "v1",
		"kind":       "ConfigMap",
		"metadata": map[string]interface{}{
			"name":      "app",
			"namespace": "default",
		},
		"data": map[string]interface{}{
			"key": value,
		},
	}}
}

// TestCompareWorkloadObjects_IgnoresServerFields covers a live object the cluster has stamped.
func TestCompareWorkloadObjects_IgnoresServerFields(t *testing.T) {
	// the live object carries fields the cluster writes
	desired := configMap("one")
	live := configMap("one")
	live.SetResourceVersion("9")
	live.SetUID("abc")
	live.SetGeneration(3)
	unstructured.SetNestedField(live.Object, "seen", "status", "phase")

	// server fields are not a change
	text, err := compareWorkloadObjects(desired, live)
	require.NoError(t, err)
	require.Empty(t, text)
}

// TestCompareWorkloadObjects_ReportsADataChange covers a proposed value the cluster does not have.
func TestCompareWorkloadObjects_ReportsADataChange(t *testing.T) {
	// the proposed data differs
	text, err := compareWorkloadObjects(configMap("two"), configMap("one"))
	require.NoError(t, err)

	// the diff names the object and both values
	require.Contains(t, text, "ConfigMap/default/app")
	require.Contains(t, text, "one")
	require.Contains(t, text, "two")
}

// TestCompareWorkloadObjects_ReportsALiveFieldTheProposalOmits covers a field only the cluster has.
func TestCompareWorkloadObjects_ReportsALiveFieldTheProposalOmits(t *testing.T) {
	// the live object carries an annotation the proposal does not
	const hotfix = "example.com/hotfix"
	live := configMap("one")
	live.SetAnnotations(map[string]string{hotfix: "manual"})

	// compare the proposal to the live object
	text, err := compareWorkloadObjects(configMap("one"), live)
	require.NoError(t, err)

	// the annotation is a removal and the proposal does not add it
	found := false
	for _, line := range strings.Split(text, "\n") {
		if !strings.Contains(line, hotfix) {
			continue
		}
		require.Truef(t, strings.HasPrefix(line, "-"), "live field is not a removal: %q\n%s", line, text)
		found = true
	}
	require.True(t, found, text)
}

// TestCompareLiveObjects_ReportsAMissingObject covers an object the cluster does not have.
func TestCompareLiveObjects_ReportsAMissingObject(t *testing.T) {
	// the getter finds nothing
	text, err := compareLiveObjects([]*unstructured.Unstructured{configMap("one")}, func(*unstructured.Unstructured) (*unstructured.Unstructured, error) {
		return nil, kubeerr.NewNotFound(schema.GroupResource{Resource: "configmaps"}, "app")
	}, nil)
	require.NoError(t, err)

	// the whole object is an addition
	require.NotEmpty(t, text)
	require.Contains(t, text, "ConfigMap/default/app")
}

// TestCompareLiveObjects_EmptyWhenNothingChanges covers a getter that returns the proposed object.
func TestCompareLiveObjects_EmptyWhenNothingChanges(t *testing.T) {
	// the cluster already has the proposed object
	desired := configMap("one")
	text, err := compareLiveObjects([]*unstructured.Unstructured{desired}, func(*unstructured.Unstructured) (*unstructured.Unstructured, error) {
		return desired, nil
	}, nil)
	require.NoError(t, err)
	require.Empty(t, text)
}

const configMapDocument = `apiVersion: v1
kind: ConfigMap
metadata:
  name: app
  namespace: default
data:
  key: one
`

const configMapOverlay = `patches:
  - target:
      kind: ConfigMap
      name: app
    patch: |-
      apiVersion: v1
      kind: ConfigMap
      metadata:
        name: app
      data:
        key: two
`

// clusterIgnoresNamespacing reports every resource as cluster-scoped.
func clusterIgnoresNamespacing(string) (bool, error) {
	return false, nil
}

// diffInstance returns an instance the proposed-object tests label.
func diffInstance() *api.KubernetesWorkloadInstance {
	return &api.KubernetesWorkloadInstance{
		Common:   api.Common{ID: util.Ptr(uint(7))},
		Instance: api.Instance{Name: util.Ptr("appinst")},
	}
}

// diffDefinition returns the definition those tests label from.
func diffDefinition() *api.KubernetesWorkloadDefinition {
	return &api.KubernetesWorkloadDefinition{
		Definition: api.Definition{Name: util.Ptr("appdef")},
	}
}

// TestProposedWorkloadObjects_RejectsADocumentWithoutAnInstance covers a document that names no instance.
func TestProposedWorkloadObjects_RejectsADocumentWithoutAnInstance(t *testing.T) {
	// the document names no workload instance
	document := configMapDocument
	_, err := proposedWorkloadObjects(&document, nil, nil, nil, "", nil)

	// the instance is what selects the workload
	require.ErrorIs(t, err, errWorkloadInstanceUnset)
}

// TestProposedWorkloadObjects_LabelsAnInstanceDocument covers a document for one instance.
func TestProposedWorkloadObjects_LabelsAnInstanceDocument(t *testing.T) {
	// the instance supplies the labels a deploy would write
	document := configMapDocument
	objects, err := proposedWorkloadObjects(
		&document,
		diffInstance(),
		diffDefinition(),
		nil,
		"",
		clusterIgnoresNamespacing,
	)
	require.NoError(t, err)

	// the object carries the instance id and the document value
	require.Len(t, objects, 1)
	require.Equal(t, "7", objects[0].GetLabels()[agent.KubernetesWorkloadInstanceLabelKey])
	require.Equal(t, "appdef", objects[0].GetLabels()["app.kubernetes.io/name"])
	value, _, _ := unstructured.NestedString(objects[0].Object, "data", "key")
	require.Equal(t, "one", value)
}

// TestProposedWorkloadObjects_RendersAnOverlayWithoutStoringIt covers an instance overlay.
func TestProposedWorkloadObjects_RendersAnOverlayWithoutStoringIt(t *testing.T) {
	// the overlay changes the compared value
	document := configMapDocument
	overlay := configMapOverlay
	instance := diffInstance()
	instance.KustomizeOverlay = &overlay
	objects, err := proposedWorkloadObjects(
		&document,
		instance,
		diffDefinition(),
		nil,
		"",
		clusterIgnoresNamespacing,
	)
	require.NoError(t, err)

	// the comparison uses the overlay and the instance still holds the overlay text
	require.Len(t, objects, 1)
	value, _, _ := unstructured.NestedString(objects[0].Object, "data", "key")
	require.Equal(t, "two", value)
	require.Equal(t, configMapOverlay, *instance.KustomizeOverlay)
}

// TestProposedWorkloadObjects_UsesStoredResources covers a diff that names an instance and no document.
func TestProposedWorkloadObjects_UsesStoredResources(t *testing.T) {
	// the stored manifest is the proposal
	jsonDefinition := datatypes.JSON([]byte(`{"apiVersion":"v1","kind":"ConfigMap","metadata":{"name":"app","namespace":"default"},"data":{"key":"one"}}`))
	objects, err := proposedWorkloadObjects(
		nil,
		diffInstance(),
		diffDefinition(),
		[]api.KubernetesWorkloadResourceInstance{{JSONDefinition: &jsonDefinition}},
		"",
		clusterIgnoresNamespacing,
	)
	require.NoError(t, err)

	// the stored value is labeled for the instance
	require.Len(t, objects, 1)
	value, _, _ := unstructured.NestedString(objects[0].Object, "data", "key")
	require.Equal(t, "one", value)
	require.Equal(t, "7", objects[0].GetLabels()[agent.KubernetesWorkloadInstanceLabelKey])
}

// TestWorkloadObjectText_DropsClusterFields covers an object the apiserver has written.
func TestWorkloadObjectText_DropsClusterFields(t *testing.T) {
	// a live object carries the fields the cluster writes
	object := configMap("one")
	object.SetResourceVersion("9")
	object.SetUID("abc")
	object.SetGeneration(3)
	object.SetCreationTimestamp(metav1.Now())
	object.SetManagedFields([]metav1.ManagedFieldsEntry{{Manager: "kubectl"}})
	object.SetAnnotations(map[string]string{
		corev1.LastAppliedConfigAnnotation: "old",
		"keep":                             "yes",
	})
	object.Object["status"] = map[string]interface{}{"phase": "ready"}

	// the comparison text keeps the proposed data and the other annotation
	text, err := workloadObjectText(object)
	require.NoError(t, err)
	require.NotContains(t, text, "resourceVersion")
	require.NotContains(t, text, "uid:")
	require.NotContains(t, text, "generation:")
	require.NotContains(t, text, "creationTimestamp")
	require.NotContains(t, text, "managedFields")
	require.NotContains(t, text, "last-applied-configuration")
	require.NotContains(t, text, "status:")
	require.Contains(t, text, "keep: \"yes\"")
	require.Contains(t, text, "key: one")
}

// TestBaselineWorkloadDefinitionID_AcceptsTheInstance covers the definition the instance records.
func TestBaselineWorkloadDefinitionID_AcceptsTheInstance(t *testing.T) {
	// the instance belongs to definition 3
	baseline := uint(3)
	instance := &api.KubernetesWorkloadInstance{KubernetesWorkloadDefinitionID: &baseline}

	// the comparison covers definition 3
	got, err := baselineWorkloadDefinitionID(instance)
	require.NoError(t, err)
	require.Equal(t, baseline, got)
}

// TestBaselineWorkloadDefinitionID_RejectsAMissingInstance covers a comparison with no instance.
func TestBaselineWorkloadDefinitionID_RejectsAMissingInstance(t *testing.T) {
	// the comparison has no workload instance to cover
	_, err := baselineWorkloadDefinitionID(nil)
	require.ErrorIs(t, err, errWorkloadInstanceUnset)
}

// TestBaselineWorkloadDefinitionID_RejectsAMissingBaseline covers an instance with no definition.
func TestBaselineWorkloadDefinitionID_RejectsAMissingBaseline(t *testing.T) {
	// the instance records no definition
	_, err := baselineWorkloadDefinitionID(&api.KubernetesWorkloadInstance{})

	// the comparison has no workload to cover
	require.ErrorIs(t, err, errBaselineWorkloadDefinitionUnset)
}

// secretObject returns a Secret whose data and stringData are the values under test.
func secretObject(data, stringData map[string]string) *unstructured.Unstructured {
	// build a secret with the supplied values
	object := &unstructured.Unstructured{Object: map[string]interface{}{
		"apiVersion": "v1",
		"kind":       "Secret",
		"metadata": map[string]interface{}{
			"name":      "app",
			"namespace": "default",
		},
	}}
	if data != nil {
		encoded := map[string]interface{}{}
		for key, value := range data {
			encoded[key] = value
		}
		object.Object["data"] = encoded
	}
	if stringData != nil {
		encoded := map[string]interface{}{}
		for key, value := range stringData {
			encoded[key] = value
		}
		object.Object["stringData"] = encoded
	}

	return object
}

// TestCompareWorkloadObjects_CoversAnUnchangedSecret covers a secret whose values match.
func TestCompareWorkloadObjects_CoversAnUnchangedSecret(t *testing.T) {
	// both sides carry the same token
	proposed := secretObject(map[string]string{"token": "same"}, map[string]string{"note": "same"})
	live := secretObject(map[string]string{"token": "same"}, map[string]string{"note": "same"})

	// equal secret values are not a change and the caller's objects stay intact
	text, err := compareWorkloadObjects(proposed, live)
	require.NoError(t, err)
	require.Empty(t, text)
	require.NotContains(t, text, "same")
	value, _, _ := unstructured.NestedString(proposed.Object, "data", "token")
	require.Equal(t, "same", value)
}

// TestCompareWorkloadObjects_CoversAChangedSecret covers a secret whose values differ.
func TestCompareWorkloadObjects_CoversAChangedSecret(t *testing.T) {
	// data and stringData both differ
	text, err := compareWorkloadObjects(
		secretObject(map[string]string{"token": "new-token"}, map[string]string{"note": "new-note"}),
		secretObject(map[string]string{"token": "old-token"}, map[string]string{"note": "old-note"}),
	)
	require.NoError(t, err)

	// the diff marks the change and omits both plaintext values
	require.Contains(t, text, redactedSecret)
	require.Contains(t, text, redactedSecretChanged)
	require.NotContains(t, text, "new-token")
	require.NotContains(t, text, "old-token")
	require.NotContains(t, text, "new-note")
	require.NotContains(t, text, "old-note")
}

// TestCompareWorkloadObjects_CoversASecretKeyOnOneSide covers a key only one secret has.
func TestCompareWorkloadObjects_CoversASecretKeyOnOneSide(t *testing.T) {
	// the proposal adds extra and drops stale
	text, err := compareWorkloadObjects(
		secretObject(map[string]string{"token": "same", "extra": "added-value"}, nil),
		secretObject(map[string]string{"token": "same", "stale": "removed-value"}, nil),
	)
	require.NoError(t, err)

	// the keys show and the values do not
	require.Contains(t, text, "extra")
	require.Contains(t, text, "stale")
	require.Contains(t, text, redactedSecret)
	require.NotContains(t, text, "added-value")
	require.NotContains(t, text, "removed-value")
	require.NotContains(t, text, redactedSecretChanged)
}

// TestCompareLiveObjects_CoversAnApiserverDefault covers a field the apiserver adds on both sides.
func TestCompareLiveObjects_CoversAnApiserverDefault(t *testing.T) {
	// the preview and the live object both carry a default the proposal omits
	proposed := configMap("two")
	previewed := configMap("two")
	require.NoError(t, unstructured.SetNestedField(previewed.Object, int64(1), "spec", "replicas"))
	live := configMap("one")
	require.NoError(t, unstructured.SetNestedField(live.Object, int64(1), "spec", "replicas"))

	// the default is absent from the diff and the data change remains
	text, err := compareLiveObjects(
		[]*unstructured.Unstructured{proposed},
		func(*unstructured.Unstructured) (*unstructured.Unstructured, error) {
			return live, nil
		},
		func(*unstructured.Unstructured) (*unstructured.Unstructured, error) {
			return previewed, nil
		},
	)
	require.NoError(t, err)
	require.NotContains(t, text, "replicas")
	require.Contains(t, text, "one")
	require.Contains(t, text, "two")
}

// TestCompareLiveObjects_AcceptsAProposedNamespace covers an object in a namespace the proposal also creates.
func TestCompareLiveObjects_AcceptsAProposedNamespace(t *testing.T) {
	// the proposal creates the namespace and one object in it
	namespace := &unstructured.Unstructured{Object: map[string]interface{}{
		"apiVersion": "v1",
		"kind":       "Namespace",
		"metadata":   map[string]interface{}{"name": "app"},
	}}
	object := configMap("one")
	object.SetNamespace("app")

	// the cluster has neither yet
	text, err := compareLiveObjects(
		[]*unstructured.Unstructured{namespace, object},
		func(*unstructured.Unstructured) (*unstructured.Unstructured, error) {
			return nil, kubeerr.NewNotFound(schema.GroupResource{Resource: "configmaps"}, "app")
		},
		func(object *unstructured.Unstructured) (*unstructured.Unstructured, error) {
			if object.GetKind() == workload_util.NamespaceKind {
				return object, nil
			}
			return nil, kubeerr.NewNotFound(schema.GroupResource{Resource: "namespaces"}, object.GetNamespace())
		},
	)
	require.NoError(t, err)
	require.Contains(t, text, "ConfigMap/app/app")
}

// TestCompareLiveObjects_RejectsAMissingNamespace covers a missing namespace the proposal does not create.
func TestCompareLiveObjects_RejectsAMissingNamespace(t *testing.T) {
	// the object names a namespace that is not in the proposal
	object := configMap("one")
	object.SetNamespace("app")
	_, err := compareLiveObjects(
		[]*unstructured.Unstructured{object},
		func(*unstructured.Unstructured) (*unstructured.Unstructured, error) {
			return nil, nil
		},
		func(object *unstructured.Unstructured) (*unstructured.Unstructured, error) {
			return nil, kubeerr.NewNotFound(schema.GroupResource{Resource: "namespaces"}, object.GetNamespace())
		},
	)
	require.Error(t, err)
}

// customResourceDefinition returns a definition that serves one kind and version.
func customResourceDefinition(group, kind, version string) *unstructured.Unstructured {
	return &unstructured.Unstructured{Object: map[string]interface{}{
		"apiVersion": "apiextensions.k8s.io/v1",
		"kind":       "CustomResourceDefinition",
		"metadata": map[string]interface{}{
			"name": strings.ToLower(kind) + "s." + group,
		},
		"spec": map[string]interface{}{
			"group": group,
			"names": map[string]interface{}{"kind": kind},
			"versions": []interface{}{
				map[string]interface{}{"name": version, "served": true},
			},
		},
	}}
}

// customResource returns one object of a kind a definition introduces.
func customResource(group, version, kind, name string) *unstructured.Unstructured {
	return &unstructured.Unstructured{Object: map[string]interface{}{
		"apiVersion": group + "/" + version,
		"kind":       kind,
		"metadata": map[string]interface{}{
			"name":      name,
			"namespace": "default",
		},
	}}
}

// noKindMatch wraps the mapper error a cluster returns for a kind it does not have.
func noKindMatch(object *unstructured.Unstructured) error {
	gvk := object.GroupVersionKind()
	return fmt.Errorf("failed to map kubernetes API version and kind: %w", &meta.NoKindMatchError{
		GroupKind:        gvk.GroupKind(),
		SearchedVersions: []string{gvk.Version},
	})
}

// TestCompareLiveObjects_AcceptsAProposedCustomResource covers a resource whose definition the proposal also creates.
func TestCompareLiveObjects_AcceptsAProposedCustomResource(t *testing.T) {
	// the proposal creates the definition and one resource of that kind
	definition := customResourceDefinition("example.com", "Widget", "v1")
	object := customResource("example.com", "v1", "Widget", "app")

	// the cluster has neither kind yet
	text, err := compareLiveObjects(
		[]*unstructured.Unstructured{definition, object},
		func(object *unstructured.Unstructured) (*unstructured.Unstructured, error) {
			if object.GetKind() == customResourceDefinitionKind {
				return nil, kubeerr.NewNotFound(schema.GroupResource{Resource: "customresourcedefinitions"}, object.GetName())
			}
			return nil, noKindMatch(object)
		},
		func(object *unstructured.Unstructured) (*unstructured.Unstructured, error) {
			if object.GetKind() == customResourceDefinitionKind {
				return object, nil
			}
			return nil, noKindMatch(object)
		},
	)
	require.NoError(t, err)
	require.Contains(t, text, "Widget/default/app")
}

// TestCompareLiveObjects_AcceptsAKindTheClusterAlreadyServes covers a custom resource whose definition is already on the cluster.
// The definition is not in this proposal.
func TestCompareLiveObjects_AcceptsAKindTheClusterAlreadyServes(t *testing.T) {
	// the proposal submits a widget and does not include its definition
	object := customResource("example.com", "v1", "Widget", "app")
	live := customResource("example.com", "v1", "Widget", "app")
	require.NoError(t, unstructured.SetNestedField(live.Object, "one", "spec", "color"))
	previewed := customResource("example.com", "v1", "Widget", "app")
	require.NoError(t, unstructured.SetNestedField(previewed.Object, "two", "spec", "color"))

	// the cluster already serves the kind, so preview and get both succeed
	text, err := compareLiveObjects(
		[]*unstructured.Unstructured{object},
		func(*unstructured.Unstructured) (*unstructured.Unstructured, error) {
			return live, nil
		},
		func(*unstructured.Unstructured) (*unstructured.Unstructured, error) {
			return previewed, nil
		},
	)
	require.NoError(t, err)
	require.Contains(t, text, "one")
	require.Contains(t, text, "two")
}

// TestCompareLiveObjects_RejectsAnUnknownKind covers a missing kind the proposal does not define.
func TestCompareLiveObjects_RejectsAnUnknownKind(t *testing.T) {
	// the object names a kind that is not in the proposal
	object := customResource("example.com", "v1", "Widget", "app")
	_, err := compareLiveObjects(
		[]*unstructured.Unstructured{object},
		func(*unstructured.Unstructured) (*unstructured.Unstructured, error) {
			return nil, nil
		},
		func(object *unstructured.Unstructured) (*unstructured.Unstructured, error) {
			return nil, noKindMatch(object)
		},
	)
	require.Error(t, err)
}

// TestCompareLiveObjects_RejectsAnUnservedCustomResourceVersion covers a version the definition does not serve.
func TestCompareLiveObjects_RejectsAnUnservedCustomResourceVersion(t *testing.T) {
	// the definition serves v1 and the object asks for v2
	definition := customResourceDefinition("example.com", "Widget", "v1")
	object := customResource("example.com", "v2", "Widget", "app")
	_, err := compareLiveObjects(
		[]*unstructured.Unstructured{definition, object},
		func(*unstructured.Unstructured) (*unstructured.Unstructured, error) {
			return nil, nil
		},
		func(object *unstructured.Unstructured) (*unstructured.Unstructured, error) {
			if object.GetKind() == customResourceDefinitionKind {
				return object, nil
			}
			return nil, noKindMatch(object)
		},
	)
	require.Error(t, err)
}

// TestCompareLiveObjects_RejectsADisabledCustomResourceVersion covers a version the definition lists and does not serve.
func TestCompareLiveObjects_RejectsADisabledCustomResourceVersion(t *testing.T) {
	// v1 is served and v1beta1 is listed with served false
	definition := customResourceDefinition("example.com", "Widget", "v1")
	require.NoError(t, unstructured.SetNestedSlice(definition.Object, []interface{}{
		map[string]interface{}{"name": "v1", "served": true},
		map[string]interface{}{"name": "v1beta1", "served": false},
	}, "spec", "versions"))
	object := customResource("example.com", "v1beta1", "Widget", "app")

	// the disabled version is not a kind this proposal makes available
	_, err := compareLiveObjects(
		[]*unstructured.Unstructured{definition, object},
		func(*unstructured.Unstructured) (*unstructured.Unstructured, error) {
			return nil, nil
		},
		func(object *unstructured.Unstructured) (*unstructured.Unstructured, error) {
			if object.GetKind() == customResourceDefinitionKind {
				return object, nil
			}
			return nil, noKindMatch(object)
		},
	)
	require.Error(t, err)
}

// TestPreviewWorkloadObject_CoversARemovedKey covers a dry-run update that drops a key.
func TestPreviewWorkloadObject_CoversARemovedKey(t *testing.T) {
	// the cluster holds two keys
	live := configMap("one")
	require.NoError(t, unstructured.SetNestedField(live.Object, "extra", "data", "other"))
	client := fakedynamic.NewSimpleDynamicClient(runtime.NewScheme(), live)
	mapper := meta.NewDefaultRESTMapper([]schema.GroupVersion{{Version: "v1"}})
	mapper.Add(schema.GroupVersionKind{Version: "v1", Kind: "ConfigMap"}, meta.RESTScopeNamespace)

	// the proposal drops one key
	preview, err := previewWorkloadObject(configMap("one"), client, mapper)
	require.NoError(t, err)
	_, found, err := unstructured.NestedString(preview.Object, "data", "other")
	require.NoError(t, err)
	require.False(t, found)

	// the call is a dry-run update
	actions := client.Actions()
	require.NotEmpty(t, actions)
	update, ok := actions[len(actions)-1].(kubetesting.UpdateActionImpl)
	require.True(t, ok)
	require.Equal(t, []string{metav1.DryRunAll}, update.GetUpdateOptions().DryRun)
}

// TestCompareRemovedObjects_CoversADeletion covers a stored object the proposal drops.
func TestCompareRemovedObjects_CoversADeletion(t *testing.T) {
	// the cluster still has the object
	live := configMap("one")
	text, err := compareRemovedObjects([]*unstructured.Unstructured{live}, func(*unstructured.Unstructured) (*unstructured.Unstructured, error) {
		return live, nil
	})
	require.NoError(t, err)

	// the diff is a deletion of that object
	require.Contains(t, text, "ConfigMap/default/app")
	require.Contains(t, text, "-data:")
}

// TestCompareRemovedObjects_AcceptsAMissingObject covers a dropped object the cluster does not have.
func TestCompareRemovedObjects_AcceptsAMissingObject(t *testing.T) {
	// the getter finds nothing
	text, err := compareRemovedObjects([]*unstructured.Unstructured{configMap("one")}, func(*unstructured.Unstructured) (*unstructured.Unstructured, error) {
		return nil, kubeerr.NewNotFound(schema.GroupResource{Resource: "configmaps"}, "app")
	})
	require.NoError(t, err)
	require.Empty(t, text)
}

// TestCompareRemovedObjects_CoversASecretDeletion covers a deleted secret.
func TestCompareRemovedObjects_CoversASecretDeletion(t *testing.T) {
	// the live secret still holds a token
	live := secretObject(map[string]string{"token": "s3cret"}, nil)
	text, err := compareRemovedObjects([]*unstructured.Unstructured{live}, func(*unstructured.Unstructured) (*unstructured.Unstructured, error) {
		return live, nil
	})
	require.NoError(t, err)

	// the deletion shows the redacted value
	require.Contains(t, text, redactedSecret)
	require.NotContains(t, text, "s3cret")
	value, _, _ := unstructured.NestedString(live.Object, "data", "token")
	require.Equal(t, "s3cret", value)
}

// TestRemovedWorkloadObjects_CoversADroppedObject covers a stored object the definition declares and the proposal drops.
func TestRemovedWorkloadObjects_CoversADroppedObject(t *testing.T) {
	// the definition declares app, extra, and its namespace. the proposal keeps app
	kept := configMap("one")
	dropped := configMap("one")
	dropped.SetName("extra")
	namespace := configMap("one")
	namespace.SetKind(workload_util.NamespaceKind)
	namespace.SetName("app")
	namespace.SetNamespace("")
	elsewhere := configMap("one")
	elsewhere.SetName("route")
	declared := []api.KubernetesWorkloadResourceInstance{
		resourceInstance(t, kept),
		resourceInstance(t, dropped),
		resourceInstance(t, namespace),
	}
	removed, err := removedWorkloadObjects(
		[]*unstructured.Unstructured{kept},
		declared,
		append(declared, resourceInstance(t, elsewhere)),
	)
	require.NoError(t, err)

	// only the declared object the proposal drops comes back
	require.Len(t, removed, 1)
	require.Equal(t, "extra", removed[0].GetName())
}

// resourceInstance wraps an object as a stored resource instance.
func resourceInstance(t *testing.T, object *unstructured.Unstructured) api.KubernetesWorkloadResourceInstance {
	t.Helper()

	// encode the object
	encoded, err := object.MarshalJSON()
	require.NoError(t, err)
	jsonDefinition := datatypes.JSON(encoded)

	return api.KubernetesWorkloadResourceInstance{JSONDefinition: &jsonDefinition}
}

// proposalWithDefinition returns a document that defines the Widget kind with the
// given scope, and holds a Widget and a ConfigMap.  An empty scope leaves the
// definition's scope out.
func proposalWithDefinition(scope string) string {
	scopeLine := ""
	if scope != "" {
		scopeLine = "  scope: " + scope + "\n"
	}

	return `apiVersion: apiextensions.k8s.io/v1
kind: CustomResourceDefinition
metadata:
  name: widgets.example.com
spec:
  group: example.com
` + scopeLine + `  names: {kind: Widget, plural: widgets}
  versions: [{name: v1, served: true, storage: true}]
---
apiVersion: example.com/v1
kind: Widget
metadata:
  name: app
---
apiVersion: v1
kind: ConfigMap
metadata:
  name: settings
`
}

// clusterWithoutWidgets answers the way cluster discovery does before a
// proposal that defines the Widget kind is applied: it serves the kinds it ships
// with and has no group version for Widget.  asked records the kinds it was asked about.
func clusterWithoutWidgets(asked *[]string) func(string) (bool, error) {
	return func(jsonDef string) (bool, error) {
		object := &unstructured.Unstructured{}
		if err := object.UnmarshalJSON([]byte(jsonDef)); err != nil {
			return false, err
		}
		*asked = append(*asked, object.GetKind())
		switch object.GetKind() {
		case "ConfigMap":
			return true, nil
		case customResourceDefinitionKind:
			return false, nil
		}

		return false, fmt.Errorf("failed to get API resource from Kubernetes: %s is not served", object.GroupVersionKind())
	}
}

// objectByKind returns the proposed object of one kind.
func objectByKind(t *testing.T, objects []*unstructured.Unstructured, kind string) *unstructured.Unstructured {
	t.Helper()

	for _, object := range objects {
		if object.GetKind() == kind {
			return object
		}
	}
	require.FailNow(t, "no proposed object of kind "+kind)

	return nil
}

// TestProposedWorkloadObjects_PlacesAProposedNamespacedKindByItsDefinition covers a
// proposal that adds a custom resource definition and an object of its kind.  The
// cluster doesn't serve the kind yet, so the object is placed by the definition's
// scope instead of failing on a discovery request that can't be answered.
func TestProposedWorkloadObjects_PlacesAProposedNamespacedKindByItsDefinition(t *testing.T) {
	document := proposalWithDefinition("Namespaced")
	var asked []string

	objects, err := proposedWorkloadObjects(&document, diffInstance(), diffDefinition(), nil, clusterWithoutWidgets(&asked))
	require.NoError(t, err)

	// the object lands in the namespace the workload's other namespaced objects do
	managed := objectByKind(t, objects, "ConfigMap").GetNamespace()
	require.NotEmpty(t, managed)
	require.Equal(t, managed, objectByKind(t, objects, "Widget").GetNamespace())

	// the cluster was never asked about the kind it doesn't serve
	require.NotContains(t, asked, "Widget")
}

// TestProposedWorkloadObjects_LeavesAProposedClusterScopedKindUnplaced covers a
// definition whose scope is Cluster: its objects take no namespace.
func TestProposedWorkloadObjects_LeavesAProposedClusterScopedKindUnplaced(t *testing.T) {
	document := proposalWithDefinition("Cluster")
	var asked []string

	objects, err := proposedWorkloadObjects(&document, diffInstance(), diffDefinition(), nil, clusterWithoutWidgets(&asked))
	require.NoError(t, err)

	require.Empty(t, objectByKind(t, objects, "Widget").GetNamespace())
	require.NotEmpty(t, objectByKind(t, objects, "ConfigMap").GetNamespace(), "the kinds the cluster serves are still placed")
}

// TestProposedWorkloadObjects_AsksTheClusterAboutAKindNoDefinitionIntroduces covers
// a kind the proposal doesn't define: the cluster's answer, an error here, still
// stops the diff, so a typo in a kind is reported and not placed by a guess.
func TestProposedWorkloadObjects_AsksTheClusterAboutAKindNoDefinitionIntroduces(t *testing.T) {
	// the document keeps the Widget and drops its definition
	document := strings.SplitN(proposalWithDefinition("Namespaced"), "---\n", 2)[1]
	var asked []string

	_, err := proposedWorkloadObjects(&document, diffInstance(), diffDefinition(), nil, clusterWithoutWidgets(&asked))

	require.ErrorContains(t, err, "is not served")
	require.Contains(t, asked, "Widget")
}

// TestProposedWorkloadObjects_AsksTheClusterWhenADefinitionHasNoScope covers a
// definition that doesn't name a valid scope: the kind goes to the cluster, as it
// did before, instead of being placed by a guess.
func TestProposedWorkloadObjects_AsksTheClusterWhenADefinitionHasNoScope(t *testing.T) {
	document := proposalWithDefinition("")
	var asked []string

	_, err := proposedWorkloadObjects(&document, diffInstance(), diffDefinition(), nil, clusterWithoutWidgets(&asked))

	require.ErrorContains(t, err, "is not served")
	require.Contains(t, asked, "Widget")
}

// TestProposedCustomResourceScopes_ReadsEachDefinitionsScope covers the scopes
// read from the definitions in a proposal: the two valid ones, and none for a
// definition without a scope, with an unknown scope or without a kind, or for an
// object that isn't a definition.
func TestProposedCustomResourceScopes_ReadsEachDefinitionsScope(t *testing.T) {
	withScope := func(kind, scope string) *unstructured.Unstructured {
		definition := customResourceDefinition("example.com", kind, "v1")
		if scope != "" {
			require.NoError(t, unstructured.SetNestedField(definition.Object, scope, "spec", "scope"))
		}

		return definition
	}
	noKind := withScope("Nameless", "Namespaced")
	unstructured.RemoveNestedField(noKind.Object, "spec", "names", "kind")

	scopes := proposedCustomResourceScopes([]*unstructured.Unstructured{
		withScope("Namespacedthing", "Namespaced"),
		withScope("Clusterthing", "Cluster"),
		withScope("Unscoped", ""),
		withScope("Odd", "Everywhere"),
		noKind,
		customResource("example.com", "v1", "Namespacedthing", "app"),
	})

	require.Equal(t, map[schema.GroupKind]bool{
		{Group: "example.com", Kind: "Namespacedthing"}: true,
		{Group: "example.com", Kind: "Clusterthing"}:    false,
	}, scopes)
}
