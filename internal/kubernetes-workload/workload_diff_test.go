package kubernetesworkload

import (
	"testing"

	"github.com/stretchr/testify/require"
	"gorm.io/datatypes"
	kubeerr "k8s.io/apimachinery/pkg/api/errors"
	"k8s.io/apimachinery/pkg/apis/meta/v1/unstructured"
	"k8s.io/apimachinery/pkg/runtime/schema"

	"github.com/threeport/threeport/internal/agent"
	v0 "github.com/threeport/threeport/pkg/api/v0"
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
	})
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
	})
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
func diffInstance() *v0.KubernetesWorkloadInstance {
	return &v0.KubernetesWorkloadInstance{
		Common:   v0.Common{ID: util.Ptr(uint(7))},
		Instance: v0.Instance{Name: util.Ptr("appinst")},
	}
}

// diffDefinition returns the definition those tests label from.
func diffDefinition() *v0.KubernetesWorkloadDefinition {
	return &v0.KubernetesWorkloadDefinition{
		Definition: v0.Definition{Name: util.Ptr("appdef")},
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
		[]v0.KubernetesWorkloadResourceInstance{{JSONDefinition: &jsonDefinition}},
		clusterIgnoresNamespacing,
	)
	require.NoError(t, err)

	// the stored value is labeled for the instance
	require.Len(t, objects, 1)
	value, _, _ := unstructured.NestedString(objects[0].Object, "data", "key")
	require.Equal(t, "one", value)
	require.Equal(t, "7", objects[0].GetLabels()[agent.KubernetesWorkloadInstanceLabelKey])
}
