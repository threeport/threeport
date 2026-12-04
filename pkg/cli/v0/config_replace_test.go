package v0

import (
	"os"
	"path/filepath"
	"testing"

	"github.com/spf13/viper"
	"github.com/stretchr/testify/require"
	"gopkg.in/yaml.v3"
)

// TestReplaceThreeportConfigRenamesTheCurrentEntry asserts an upgrade keeps one
// config entry by writing the new name over the current entry.
func TestReplaceThreeportConfigRenamesTheCurrentEntry(t *testing.T) {
	// start from a current entry and a stale entry that already has the new name
	path := filepath.Join(t.TempDir(), "config.yaml")
	err := os.WriteFile(path, []byte("{}\n"), 0o600)
	require.NoError(t, err)
	viper.SetConfigFile(path)
	viper.SetConfigType("yaml")
	err = viper.ReadInConfig()
	require.NoError(t, err)
	threeportConfig := &ThreeportConfig{
		ControlPlanes: []ControlPlane{
			{Name: "genesis-04"},
			{Name: "genesis-06", APIServer: "https://stale"},
			{Name: "genesis-05", APIServer: "https://old"},
		},
	}

	// rename the current entry and drop the stale copy of the new name
	err = replaceThreeportConfig(threeportConfig, "genesis-05", &ControlPlane{
		Name:      "genesis-06",
		APIServer: "https://new",
	})
	require.NoError(t, err)

	// assert the file has the renamed entry and the unrelated one
	require.Len(t, threeportConfig.ControlPlanes, 2)
	require.Equal(t, "genesis-04", threeportConfig.ControlPlanes[0].Name)
	require.Equal(t, "genesis-06", threeportConfig.ControlPlanes[1].Name)
	require.Equal(t, "https://new", threeportConfig.ControlPlanes[1].APIServer)
	saved, err := os.ReadFile(path)
	require.NoError(t, err)
	var written struct {
		CurrentControlPlane string `yaml:"currentcontrolplane"`
	}
	err = yaml.Unmarshal(saved, &written)
	require.NoError(t, err)
	require.Equal(t, "genesis-06", written.CurrentControlPlane)
}
