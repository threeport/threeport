package helmworkload

import (
	"testing"

	"github.com/stretchr/testify/assert"

	v0 "github.com/threeport/threeport/pkg/api/v0"
)

// These cover helmReleaseName's length cap. Helm rejects any release name longer
// than 53 characters, which strands both install and uninstall and makes the
// controller retry forever, so a derived name must stay within the limit while
// remaining unique across instances.

// instanceNamed returns a helm workload instance with the given name.
func instanceNamed(name string) *v0.HelmWorkloadInstance {
	return &v0.HelmWorkloadInstance{Instance: v0.Instance{Name: strPtr(name)}}
}

func TestHelmReleaseNameShortNameUnchanged(t *testing.T) {
	// a name that already fits must be returned exactly, so existing releases
	// keep the name they were installed under
	got := helmReleaseName(instanceNamed("observability"))
	assert.Equal(t, "observability-release", got)
	assert.LessOrEqual(t, len(got), maxHelmReleaseNameLen)
}

func TestHelmReleaseNameLongNameIsCapped(t *testing.T) {
	// an instance name long enough to push "<name>-release" past the limit
	long := "my-observability-platform-kube-prometheus-stack-grafana"
	got := helmReleaseName(instanceNamed(long))

	assert.LessOrEqual(t, len(got), maxHelmReleaseNameLen,
		"shortened name must not exceed the cap")
	assert.Equal(t, maxHelmReleaseNameLen, len(got),
		"a shortened name fills the full budget")
	// the readable front of the original name survives
	assert.Contains(t, got, "my-observability-platform")
}

func TestHelmReleaseNameIsDeterministic(t *testing.T) {
	// the same instance name must always map to the same release name, or an
	// update or delete could not find the release installed earlier
	long := "my-observability-platform-kube-prometheus-stack-grafana"
	a := helmReleaseName(instanceNamed(long))
	b := helmReleaseName(instanceNamed(long))
	assert.Equal(t, a, b)
}

func TestHelmReleaseNameAvoidsCollision(t *testing.T) {
	// two long names that differ only in the truncated tail must still produce
	// different release names, so one install cannot overwrite the other
	base := "my-observability-platform-kube-prometheus-stack-"
	a := helmReleaseName(instanceNamed(base + "aaaa"))
	b := helmReleaseName(instanceNamed(base + "bbbb"))
	assert.NotEqual(t, a, b)
}
