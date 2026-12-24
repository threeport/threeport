package helmworkload

import (
	"bytes"
	"fmt"
	"strings"
	"testing"

	"github.com/stretchr/testify/require"
	"gorm.io/datatypes"
	"helm.sh/helm/v3/pkg/releaseutil"

	"github.com/threeport/threeport/internal/agent"
	v0 "github.com/threeport/threeport/pkg/api/v0"
	tp_errors "github.com/threeport/threeport/pkg/errors/v0"
	util "github.com/threeport/threeport/pkg/util/v0"
)

// testPostRenderer returns a post renderer over a minimal definition and
// instance.
func testPostRenderer() *ThreeportPostRenderer {
	return &ThreeportPostRenderer{
		HelmWorkloadDefinition: &v0.HelmWorkloadDefinition{
			Definition: v0.Definition{Name: util.Ptr("a-chart")},
		},
		HelmWorkloadInstance: &v0.HelmWorkloadInstance{
			Common:           v0.Common{ID: util.Ptr(uint(7))},
			Instance:         v0.Instance{Name: util.Ptr("a-release")},
			ReleaseNamespace: util.Ptr("a-namespace"),
		},
	}
}

// renderedChart returns a manifest stream of several documents, as helm hands
// to a post renderer.
func renderedChart() *bytes.Buffer {
	var manifests strings.Builder
	for _, name := range []string{"one", "two", "three", "four", "five", "six", "seven", "eight"} {
		manifests.WriteString(fmt.Sprintf(
			"---\napiVersion: v1\nkind: ConfigMap\nmetadata:\n  name: %s\ndata:\n  key: value\n",
			name,
		))
	}

	return bytes.NewBufferString(manifests.String())
}

// TestPostRendererIsDeterministic covers the property every comparison against
// a deployed release rests on.
//
// The renderer splits the manifest stream with helm's SplitManifests, which
// returns a map. Ranging over a map visits its keys in a random order, so
// without sorting the same chart renders to a different manifest on every run:
// helm records a new revision each upgrade and any diff against the deployed
// release reports a change that is not there.
func TestPostRendererIsDeterministic(t *testing.T) {
	renderer := testPostRenderer()

	first, err := renderer.Run(renderedChart())
	require.NoError(t, err)

	for attempt := 0; attempt < 20; attempt++ {
		again, err := renderer.Run(renderedChart())
		require.NoError(t, err)
		require.Equal(
			t, first.String(), again.String(),
			"the same chart rendered differently on attempt %d", attempt+1,
		)
	}
}

// the order has to be the chart's own, not merely a stable one, or the manifest
// no longer reflects the order helm rendered
func TestPostRendererKeepsChartOrder(t *testing.T) {
	rendered, err := testPostRenderer().Run(renderedChart())
	require.NoError(t, err)

	var order []int
	for _, name := range []string{"one", "two", "three", "four", "five", "six", "seven", "eight"} {
		index := strings.Index(rendered.String(), "name: "+name)
		require.NotEqual(t, -1, index, "%s is missing from the rendered output", name)
		order = append(order, index)
	}

	for i := 1; i < len(order); i++ {
		require.Less(t, order[i-1], order[i], "the manifests are not in chart order")
	}
}

// additionalConfigMap is a resource added to a chart's own.
const additionalConfigMap = `{"apiVersion":"v1","kind":"ConfigMap","metadata":{"name":"added"}}`

// TestPostRendererKeepsTheChartBesideAdditionalResources covers a chart with
// resources added to it, such as the secrets of a secret instance: a manifest
// that lost the chart would have helm delete everything the chart deployed.
func TestPostRendererKeepsTheChartBesideAdditionalResources(t *testing.T) {
	// add one resource to a chart of eight
	renderer := testPostRenderer()
	renderer.HelmWorkloadInstance.AdditionalResources = &datatypes.JSONSlice[datatypes.JSON]{
		datatypes.JSON(additionalConfigMap),
	}
	rendered, err := renderer.Run(renderedChart())
	require.NoError(t, err)

	// both are in the manifest
	require.Contains(t, rendered.String(), "name: one\n")
	require.Contains(t, rendered.String(), "name: added\n")
	require.Len(t, releaseutil.SplitManifests(rendered.String()), 9)
}

// TestPostRendererLabelsAdditionalResources covers the label that tells other
// workloads in the namespace which helm workload an object belongs to.
func TestPostRendererLabelsAdditionalResources(t *testing.T) {
	// render a chart that is only the added resource
	renderer := testPostRenderer()
	renderer.HelmWorkloadInstance.AdditionalResources = &datatypes.JSONSlice[datatypes.JSON]{
		datatypes.JSON(additionalConfigMap),
	}
	rendered, err := renderer.Run(&bytes.Buffer{})
	require.NoError(t, err)

	// it carries the instance's ID
	require.Contains(t, rendered.String(), agent.HelmWorkloadInstanceLabelKey+": \"7\"")
}

// chartNamespace is a namespace that a chart declares.
const chartNamespace = "---\napiVersion: v1\nkind: Namespace\nmetadata:\n  name: extra\n"

// TestPostRendererKeepsAChartNamespace covers a namespace in a chart: helm must
// not delete it with the release, since another workload can be using it.
func TestPostRendererKeepsAChartNamespace(t *testing.T) {
	// render a chart that declares a namespace beside its other resources
	manifests := renderedChart()
	manifests.WriteString(chartNamespace)
	rendered, err := testPostRenderer().Run(manifests)
	require.NoError(t, err)

	// only the namespace is kept
	require.Equal(t, 1, strings.Count(rendered.String(), "helm.sh/resource-policy: keep"))

	// it carries the label the cleanup finds it by
	documents := strings.Split(rendered.String(), "---\n")
	for _, document := range documents {
		if strings.Contains(document, "kind: Namespace") {
			require.Contains(t, document, agent.HelmWorkloadInstanceLabelKey+": \"7\"")
		}
	}
}

// TestPostRendererRefusesANamespaceInASharedOne covers a chart that declares a
// namespace while its instance deploys into one that another workload owns.
func TestPostRendererRefusesANamespaceInASharedOne(t *testing.T) {
	// render the chart for an instance that joined a namespace
	renderer := testPostRenderer()
	renderer.HelmWorkloadInstance.NamespaceKubernetesWorkloadInstanceID = util.Ptr(uint(3))
	manifests := renderedChart()
	manifests.WriteString(chartNamespace)
	_, err := renderer.Run(manifests)

	// the user gets an event that says why
	var withEvent *tp_errors.ErrWithEvent
	require.ErrorAs(t, err, &withEvent)
	require.Contains(t, *withEvent.Event.Note, "a-namespace")

	// a chart with no namespace is rendered
	_, err = renderer.Run(renderedChart())
	require.NoError(t, err)
}
