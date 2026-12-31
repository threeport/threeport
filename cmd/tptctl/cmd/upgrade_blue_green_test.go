package cmd

import (
	"testing"

	"github.com/spf13/cobra"
	"github.com/stretchr/testify/require"
)

// TestUpgradeBlueGreenFlags covers the flags the blue-green command accepts.
func TestUpgradeBlueGreenFlags(t *testing.T) {
	// both blue-green commands name the copy of the connected control plane or of a child
	for _, cmd := range []*cobra.Command{UpgradeBlueGreenCmd, UpgradeModuleBlueGreenCmd} {
		require.NotNil(t, cmd.Flags().Lookup("new-control-plane-name"))
		require.NotNil(t, cmd.Flags().Lookup("new-child-control-plane-name"))
	}
	require.Nil(t, UpgradeBlueGreenCmd.Flags().Lookup("name"))
	require.Nil(t, UpgradeBlueGreenCmd.Flags().Lookup("namespace"))
	require.NotNil(t, UpgradeBlueGreenCmd.Flags().Lookup("control-plane-image-tag"))
	require.NotNil(t, UpgradeBlueGreenCmd.Flags().Lookup("control-plane-image-namespace"))

	// the connection flag stays on the parent, and the changed control plane is separate
	for _, cmd := range []*cobra.Command{upgradeControlPlaneCmd, UpgradeModuleCmd} {
		require.NotNil(t, cmd.PersistentFlags().Lookup("control-plane-name"))
		require.NotNil(t, cmd.PersistentFlags().Lookup("child-control-plane-name"))

		// the old name still works and is marked deprecated
		old := cmd.PersistentFlags().Lookup("old-control-plane-name")
		require.NotNil(t, old)
		require.NotEmpty(t, old.Deprecated)
	}
}
