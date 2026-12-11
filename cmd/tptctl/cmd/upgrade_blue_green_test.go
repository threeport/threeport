package cmd

import (
	"testing"

	"github.com/spf13/cobra"
	"github.com/spf13/pflag"
	"github.com/stretchr/testify/require"
)

// TestUpgradeBlueGreenFlags covers the flags the blue-green command accepts.
func TestUpgradeBlueGreenFlags(t *testing.T) {
	// the new name is required, and the image flags are optional
	require.NotNil(t, UpgradeBlueGreenCmd.Flags().Lookup("new-control-plane-name"))
	require.Nil(t, UpgradeBlueGreenCmd.Flags().Lookup("name"))
	require.Nil(t, UpgradeBlueGreenCmd.Flags().Lookup("namespace"))
	require.NotNil(t, UpgradeBlueGreenCmd.Flags().Lookup("control-plane-image-tag"))
	require.NotNil(t, UpgradeBlueGreenCmd.Flags().Lookup("control-plane-image-namespace"))

	// the connection flag stays on the parent, and the changed control plane is separate
	require.NotNil(t, upgradeControlPlaneCmd.PersistentFlags().Lookup("control-plane-name"))
	require.NotNil(t, upgradeControlPlaneCmd.PersistentFlags().Lookup(upgradeOldControlPlaneFlag))
	require.NotNil(t, UpgradeModuleCmd.PersistentFlags().Lookup("control-plane-name"))
	require.NotNil(t, UpgradeModuleCmd.PersistentFlags().Lookup(upgradeOldControlPlaneFlag))
	require.NotNil(t, UpgradeModuleBlueGreenCmd.Flags().Lookup("new-control-plane-name"))
}

// TestModuleBlueGreenFlags covers the module flags of the two module upgrade
// commands: blue-green names the old and the new module, and an optional
// namespace for the new one, and only the image command takes --module-name.
func TestModuleBlueGreenFlags(t *testing.T) {
	required := func(flag *pflag.Flag) bool {
		return len(flag.Annotations[cobra.BashCompOneRequiredFlag]) > 0
	}

	// assert blue-green requires both module names and leaves the namespace optional
	for _, name := range []string{"old-module-name", "new-module-name"} {
		flag := UpgradeModuleBlueGreenCmd.Flags().Lookup(name)
		require.NotNil(t, flag, "blue-green has no --%s", name)
		require.True(t, required(flag), "--%s is not required", name)
	}
	namespace := UpgradeModuleBlueGreenCmd.Flags().Lookup("new-module-namespace")
	require.NotNil(t, namespace)
	require.False(t, required(namespace))

	// assert --module-name names the module only on the image command
	require.Nil(t, UpgradeModuleBlueGreenCmd.Flags().Lookup("module-name"))
	require.Nil(t, UpgradeModuleCmd.PersistentFlags().Lookup("module-name"))
	moduleName := UpgradeModuleInPlaceCmd.Flags().Lookup("module-name")
	require.NotNil(t, moduleName)
	require.True(t, required(moduleName))

	// assert the image command gains none of the blue-green module flags
	for _, name := range []string{"old-module-name", "new-module-name", "new-module-namespace"} {
		require.Nil(t, UpgradeModuleInPlaceCmd.Flags().Lookup(name), "image has --%s", name)
	}

	// assert the image flags stay on both commands
	require.NotNil(t, UpgradeModuleCmd.PersistentFlags().Lookup("module-image-namespace"))
	require.NotNil(t, UpgradeModuleCmd.PersistentFlags().Lookup("module-image-tag"))
}
