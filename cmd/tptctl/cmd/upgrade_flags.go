package cmd

import (
	"fmt"

	"github.com/spf13/cobra"
)

const (
	upgradeChildControlPlaneFlag    = "child-control-plane-name"
	upgradeOldControlPlaneFlag      = "old-control-plane-name"
	upgradeNewControlPlaneFlag      = "new-control-plane-name"
	upgradeNewChildControlPlaneFlag = "new-child-control-plane-name"
)

// upgradeChildControlPlaneName names the child an upgrade changes.
// An empty value changes the connected control plane.
var upgradeChildControlPlaneName string

// upgradeNewControlPlaneName names the copy of the connected control plane.
var upgradeNewControlPlaneName string

// upgradeNewChildControlPlaneName names the copy of a child.
var upgradeNewChildControlPlaneName string

// addChildControlPlaneFlags registers the flag that names a child on an upgrade
// command and its subcommands, with the deprecated name it replaces.
func addChildControlPlaneFlags(cmd *cobra.Command) {
	cmd.PersistentFlags().StringVar(
		&upgradeChildControlPlaneName,
		upgradeChildControlPlaneFlag, "",
		"Name of the child control plane this upgrade changes. Empty changes the connected control plane.",
	)

	// the old name sets the same value, and is removed in v0.9
	cmd.PersistentFlags().StringVar(
		&upgradeChildControlPlaneName,
		upgradeOldControlPlaneFlag, "",
		"Name of the child control plane this upgrade changes.",
	)
	cmd.PersistentFlags().MarkDeprecated(
		upgradeOldControlPlaneFlag,
		fmt.Sprintf("use --%s instead", upgradeChildControlPlaneFlag),
	)
	cmd.MarkFlagsMutuallyExclusive(upgradeChildControlPlaneFlag, upgradeOldControlPlaneFlag)
}

// addNewControlPlaneFlags registers the flags that name the new control plane
// on a blue-green command. newControlPlaneName checks which one is required.
func addNewControlPlaneFlags(cmd *cobra.Command) {
	cmd.Flags().StringVar(
		&upgradeNewControlPlaneName,
		upgradeNewControlPlaneFlag, "",
		"Name of the new control plane. Required when upgrading the connected control plane.",
	)
	cmd.Flags().StringVar(
		&upgradeNewChildControlPlaneName,
		upgradeNewChildControlPlaneFlag, "",
		fmt.Sprintf("Name of the new child control plane. Required with --%s.", upgradeChildControlPlaneFlag),
	)
	cmd.MarkFlagsMutuallyExclusive(upgradeNewControlPlaneFlag, upgradeNewChildControlPlaneFlag)
}

// newControlPlaneName returns the name of the control plane a blue-green
// command creates. The connected control plane and a child each have their own
// flag for it, so a name given for the wrong one is refused.
func newControlPlaneName(cmd *cobra.Command) (string, error) {
	// the connected control plane is copied when no child is named
	if upgradeChildControlPlaneName == "" {
		if upgradeNewChildControlPlaneName != "" {
			return "", fmt.Errorf(
				"--%s needs --%s: use --%s to name the copy of the connected control plane",
				upgradeNewChildControlPlaneFlag, upgradeChildControlPlaneFlag, upgradeNewControlPlaneFlag,
			)
		}
		if upgradeNewControlPlaneName == "" {
			return "", fmt.Errorf("--%s is required", upgradeNewControlPlaneFlag)
		}
		return upgradeNewControlPlaneName, nil
	}

	if upgradeNewChildControlPlaneName != "" {
		return upgradeNewChildControlPlaneName, nil
	}
	if upgradeNewControlPlaneName == "" {
		return "", fmt.Errorf("--%s is required to upgrade a child", upgradeNewChildControlPlaneFlag)
	}

	// the deprecated child flag still takes the new name it was released with
	if !cmd.Flags().Changed(upgradeOldControlPlaneFlag) {
		return "", fmt.Errorf(
			"--%s can't be used with --%s: use --%s",
			upgradeNewControlPlaneFlag, upgradeChildControlPlaneFlag, upgradeNewChildControlPlaneFlag,
		)
	}
	cmd.PrintErrf(
		"Flag --%s has been deprecated for a child, use --%s instead\n",
		upgradeNewControlPlaneFlag, upgradeNewChildControlPlaneFlag,
	)
	return upgradeNewControlPlaneName, nil
}
