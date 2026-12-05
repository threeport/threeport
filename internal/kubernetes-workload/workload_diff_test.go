package kubernetesworkload

import (
	"testing"

	"github.com/stretchr/testify/require"
	"gorm.io/datatypes"
	kubeerr "k8s.io/apimachinery/pkg/api/errors"
	"k8s.io/apimachinery/pkg/api/meta"
	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"
	"k8s.io/apimachinery/pkg/apis/meta/v1/unstructured"
	"k8s.io/apimachinery/pkg/runtime"
	"k8s.io/apimachinery/pkg/runtime/schema"
	fakedynamic "k8s.io/client-go/dynamic/fake"
	kubetesting "k8s.io/client-go/testing"

	"github.com/threeport/threeport/internal/agent"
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

// TestProposedWorkloadObjects_LeavesADocumentWithoutAnInstance covers a document that names no instance.
func TestProposedWorkloadObjects_LeavesADocumentWithoutAnInstance(t *testing.T) {
	// the document is the whole proposal
	document := configMapDocument
	objects, err := proposedWorkloadObjects(&document, nil, nil, nil, nil)
	require.NoError(t, err)

	// the object keeps its namespace and gains no deploy label
	require.Len(t, objects, 1)
	require.Equal(t, "default", objects[0].GetNamespace())
	require.Empty(t, objects[0].GetLabels())
	value, _, _ := unstructured.NestedString(objects[0].Object, "data", "key")
	require.Equal(t, "one", value)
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
		clusterIgnoresNamespacing,
	)
	require.NoError(t, err)

	// the stored value is labeled for the instance
	require.Len(t, objects, 1)
	value, _, _ := unstructured.NestedString(objects[0].Object, "data", "key")
	require.Equal(t, "one", value)
	require.Equal(t, "7", objects[0].GetLabels()[agent.KubernetesWorkloadInstanceLabelKey])
}

// TestBaselineWorkloadDefinitionID_RejectsAnotherDefinition covers an instance of another definition.
func TestBaselineWorkloadDefinitionID_RejectsAnotherDefinition(t *testing.T) {
	// the row names definition 3 and the instance belongs to definition 9
	baseline := uint(3)
	other := uint(9)
	diff := &api.KubernetesWorkloadDiff{BaselineKubernetesWorkloadDefinitionID: &baseline}
	instance := &api.KubernetesWorkloadInstance{KubernetesWorkloadDefinitionID: &other}

	// the instance is not the workload the row names
	_, err := baselineWorkloadDefinitionID(diff, instance)
	require.ErrorIs(t, err, errWorkloadInstanceBaselineMismatch)
}

// TestBaselineWorkloadDefinitionID_AcceptsTheInstance covers an instance of the baseline definition.
func TestBaselineWorkloadDefinitionID_AcceptsTheInstance(t *testing.T) {
	// the instance belongs to the baseline
	baseline := uint(3)
	diff := &api.KubernetesWorkloadDiff{BaselineKubernetesWorkloadDefinitionID: &baseline}
	instance := &api.KubernetesWorkloadInstance{KubernetesWorkloadDefinitionID: &baseline}

	// the comparison covers definition 3
	got, err := baselineWorkloadDefinitionID(diff, instance)
	require.NoError(t, err)
	require.Equal(t, baseline, got)
}

// TestBaselineWorkloadDefinitionID_AllowsADocumentWithoutAnInstance covers a document and no instance.
func TestBaselineWorkloadDefinitionID_AllowsADocumentWithoutAnInstance(t *testing.T) {
	// the row names definition 3
	baseline := uint(3)
	diff := &api.KubernetesWorkloadDiff{BaselineKubernetesWorkloadDefinitionID: &baseline}

	// a document still covers that definition
	got, err := baselineWorkloadDefinitionID(diff, nil)
	require.NoError(t, err)
	require.Equal(t, baseline, got)
}

// TestBaselineWorkloadDefinitionID_RejectsAMissingBaseline covers a row with no baseline.
func TestBaselineWorkloadDefinitionID_RejectsAMissingBaseline(t *testing.T) {
	// the row names no definition
	_, err := baselineWorkloadDefinitionID(&api.KubernetesWorkloadDiff{}, nil)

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
			if object.GetKind() == namespaceKind {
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
	namespace.SetKind(namespaceKind)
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

// TestPlaceDocumentNamespaces_CoversANamespacedManifest covers an empty namespace on a namespaced kind.
func TestPlaceDocumentNamespaces_CoversANamespacedManifest(t *testing.T) {
	// the manifest sets no namespace
	object := configMap("one")
	object.SetNamespace("")

	// a namespaced kind gets the default namespace
	err := placeDocumentNamespaces([]*unstructured.Unstructured{object}, func(string) (bool, error) {
		return true, nil
	})
	require.NoError(t, err)
	require.Equal(t, documentNamespace, object.GetNamespace())
}

// TestPlaceDocumentNamespaces_CoversAClusterScopedManifest covers an empty namespace on a cluster-scoped kind.
func TestPlaceDocumentNamespaces_CoversAClusterScopedManifest(t *testing.T) {
	// the manifest sets no namespace
	object := configMap("one")
	object.SetNamespace("")
	object.SetKind("Namespace")

	// a cluster-scoped kind stays cluster-scoped
	err := placeDocumentNamespaces([]*unstructured.Unstructured{object}, func(string) (bool, error) {
		return false, nil
	})
	require.NoError(t, err)
	require.Empty(t, object.GetNamespace())
}

// TestPlaceDocumentNamespaces_AcceptsASetNamespace covers a manifest that already names a namespace.
func TestPlaceDocumentNamespaces_AcceptsASetNamespace(t *testing.T) {
	// the manifest names its namespace
	object := configMap("one")
	object.SetNamespace("other")

	// the named namespace stays
	err := placeDocumentNamespaces([]*unstructured.Unstructured{object}, func(string) (bool, error) {
		return true, nil
	})
	require.NoError(t, err)
	require.Equal(t, "other", object.GetNamespace())
}

// TestSameRuntime_RejectsADifferentRuntime covers a diff and an instance on different runtimes.
func TestSameRuntime_RejectsADifferentRuntime(t *testing.T) {
	// the two ids differ
	err := sameRuntime(
		&api.KubernetesWorkloadDiff{KubernetesRuntimeInstanceID: util.Ptr(uint(1))},
		&api.KubernetesWorkloadInstance{KubernetesRuntimeInstanceID: util.Ptr(uint(2))},
	)
	require.Error(t, err)
}

// TestSameRuntime_AcceptsAMatchingRuntime covers a diff and an instance on one runtime.
func TestSameRuntime_AcceptsAMatchingRuntime(t *testing.T) {
	// the two ids match
	err := sameRuntime(
		&api.KubernetesWorkloadDiff{KubernetesRuntimeInstanceID: util.Ptr(uint(1))},
		&api.KubernetesWorkloadInstance{KubernetesRuntimeInstanceID: util.Ptr(uint(1))},
	)
	require.NoError(t, err)
}

// TestSameRuntime_AcceptsOneRuntime covers a diff that names only one of the two runtimes.
func TestSameRuntime_AcceptsOneRuntime(t *testing.T) {
	// an instance alone and a diff alone each name one runtime
	require.NoError(t, sameRuntime(
		&api.KubernetesWorkloadDiff{KubernetesRuntimeInstanceID: util.Ptr(uint(1))},
		nil,
	))
	require.NoError(t, sameRuntime(
		&api.KubernetesWorkloadDiff{},
		&api.KubernetesWorkloadInstance{KubernetesRuntimeInstanceID: util.Ptr(uint(2))},
	))
}
