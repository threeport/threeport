package v0

import (
	"fmt"
	"testing"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
	yaml "sigs.k8s.io/yaml"

	util "github.com/threeport/threeport/pkg/util/v0"
)

// TestKubernetesWorkloadDiffConfigDeleteRejectsAMissingName covers a delete with no name.
func TestKubernetesWorkloadDiffConfigDeleteRejectsAMissingName(t *testing.T) {
	// an empty config has no name
	config := KubernetesWorkloadDiffConfig{}

	// delete reports the missing name and does not look up a row
	_, err := config.Delete(nil, "")
	require.ErrorContains(t, err, "missing required field in config: Name")
}

// TestKubernetesWorkloadDiffConfigValidateAcceptsAnInstance covers a proposal
// named for its workload instance.
func TestKubernetesWorkloadDiffConfigValidateAcceptsAnInstance(t *testing.T) {
	// name the proposal for the workload
	config := KubernetesWorkloadDiffConfig{
		KubernetesWorkloadDiff: KubernetesWorkloadDiffValues{
			Name: util.Ptr("app-proposal"),
			KubernetesWorkloadInstance: &KubernetesWorkloadInstanceValues{
				Name: util.Ptr("app"),
			},
			YAMLDocument: util.Ptr("kind: ConfigMap"),
		},
	}

	// the named instance is enough
	assert.NoError(t, config.Validate())
}

// TestKubernetesWorkloadDiffConfigValidateRejectsAMissingInstance covers a config
// with no workload instance.
func TestKubernetesWorkloadDiffConfigValidateRejectsAMissingInstance(t *testing.T) {
	// set only the name and the manifest
	config := KubernetesWorkloadDiffConfig{
		KubernetesWorkloadDiff: KubernetesWorkloadDiffValues{
			Name:         util.Ptr("app-proposal"),
			YAMLDocument: util.Ptr("kind: ConfigMap"),
		},
	}

	// the instance selects the workload
	assert.ErrorContains(t, config.Validate(), "KubernetesWorkloadInstance.Name")
}

// TestKubernetesWorkloadDiffConfigCarriesTheProposal covers the config a create
// command reads.
func TestKubernetesWorkloadDiffConfigCarriesTheProposal(t *testing.T) {
	// read the proposal config
	var config KubernetesWorkloadDiffConfig
	err := yaml.UnmarshalStrict([]byte(`
KubernetesWorkloadDiff:
  Name: app-proposal
  KubernetesWorkloadInstance:
    Name: app
  YAMLDocument: |
    kind: ConfigMap
`), &config)
	require.NoError(t, err)

	// the proposal keeps the workload name and the proposed manifests
	require.NotNil(t, config.KubernetesWorkloadDiff.Name)
	assert.Equal(t, "app-proposal", *config.KubernetesWorkloadDiff.Name)
	require.NotNil(t, config.KubernetesWorkloadDiff.KubernetesWorkloadInstance)
	assert.Equal(t, "app", *config.KubernetesWorkloadDiff.KubernetesWorkloadInstance.Name)
	assert.Contains(t, *config.KubernetesWorkloadDiff.YAMLDocument, "kind: ConfigMap")
}

// TestKubernetesWorkloadDiffConfigRejectsARuntimeOrBaseline covers a config
// that names a runtime or a baseline definition.
func TestKubernetesWorkloadDiffConfigRejectsARuntimeOrBaseline(t *testing.T) {
	fields := []string{
		"KubernetesRuntimeInstance",
		"BaselineKubernetesWorkloadDefinition",
	}

	// strict unmarshal rejects each unknown field
	for _, field := range fields {
		var config KubernetesWorkloadDiffConfig
		err := yaml.UnmarshalStrict([]byte(fmt.Sprintf(`
KubernetesWorkloadDiff:
  Name: app-proposal
  KubernetesWorkloadInstance:
    Name: app
  %s:
    Name: app
`, field)), &config)
		require.ErrorContains(t, err, field)
	}
}
