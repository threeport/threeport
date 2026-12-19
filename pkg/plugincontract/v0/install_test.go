package plugincontract

import (
	"fmt"
	"os"
	"testing"

	"github.com/spf13/cobra"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"

	installer "github.com/threeport/threeport/pkg/threeport-installer/v0"
)

// recorder stands in for a test so the failure AssertInstallContract reports can be inspected.
type recorder struct {
	testing.TB
	errors []string
}

func (r *recorder) Errorf(format string, args ...any) {
	r.errors = append(r.errors, fmt.Sprintf(format, args...))
}

// installFlags registers the flags the generated install command has.
func installFlags(command *cobra.Command) {
	flags := command.Flags()
	flags.Bool("debug", false, "")
	flags.StringP("control-plane-image-namespace", "r", "registry.example", "")
	flags.StringP("control-plane-image-tag", "t", "v0.0.0", "")
	flags.String("control-plane-name", "", "")
	flags.String(installer.ModuleNamespaceFlag, "", "")
	flags.String("image-pull-secret-file", "", "")
}

// pluginRoot returns a root command with an install command that has the
// generated flags, then runs customize on the install command.
func pluginRoot(customize func(install *cobra.Command)) *cobra.Command {
	root := &cobra.Command{Use: "plugin"}
	root.PersistentFlags().String("threeport-config", "", "")
	install := &cobra.Command{
		Use:  "install",
		Args: cobra.NoArgs,
		// a run that would need a cluster must never be called
		PreRun: func(*cobra.Command, []string) { panic("PreRun must not be called") },
		Run:    func(*cobra.Command, []string) { panic("Run must not be called") },
	}
	installFlags(install)
	if customize != nil {
		customize(install)
	}
	root.AddCommand(install)

	return root
}

func check(t *testing.T, root *cobra.Command) *recorder {
	t.Helper()
	r := &recorder{TB: t}
	AssertInstallContract(r, root)

	return r
}

// TestAssertInstallContractPassesTheGeneratedFlags covers a plugin that keeps
// the flags the install job passes.
func TestAssertInstallContractPassesTheGeneratedFlags(t *testing.T) {
	assert.Empty(t, check(t, pluginRoot(nil)).errors)
}

// TestAssertInstallContractPassesOptionalFlags covers a module that adds a flag
// of its own with a default, which the job need not pass.
func TestAssertInstallContractPassesOptionalFlags(t *testing.T) {
	root := pluginRoot(func(install *cobra.Command) {
		install.Flags().String("region", "us-east-1", "")
	})
	assert.Empty(t, check(t, root).errors)
}

// TestAssertInstallContractFailsOnARequiredFlag covers a module that adds a
// required flag: the job does not pass it, so the install would fail on a child.
func TestAssertInstallContractFailsOnARequiredFlag(t *testing.T) {
	root := pluginRoot(func(install *cobra.Command) {
		install.Flags().String("region", "", "")
		require.NoError(t, install.MarkFlagRequired("region"))
	})

	r := check(t, root)
	require.NotEmpty(t, r.errors)
	assert.Contains(t, r.errors[0], `required flag(s) "region" not set`)
}

// TestAssertInstallContractFailsOnAMissingFlag covers a plugin that renames a
// flag the job passes.
func TestAssertInstallContractFailsOnAMissingFlag(t *testing.T) {
	root := &cobra.Command{Use: "plugin"}
	install := &cobra.Command{Use: "install", Run: func(*cobra.Command, []string) {}}
	install.Flags().String("control-plane-image-namespace", "", "")
	install.Flags().String("image-tag", "", "")
	install.Flags().String(installer.ModuleNamespaceFlag, "", "")
	root.AddCommand(install)

	r := check(t, root)
	require.NotEmpty(t, r.errors)
	assert.Contains(t, r.errors[0], "unknown flag: --control-plane-image-tag")
}

// TestAssertInstallContractFailsOnAMissingModuleNamespaceFlag covers the
// argument the job passes only when the request names a module namespace.
func TestAssertInstallContractFailsOnAMissingModuleNamespaceFlag(t *testing.T) {
	root := &cobra.Command{Use: "plugin"}
	install := &cobra.Command{Use: "install", Run: func(*cobra.Command, []string) {}}
	install.Flags().String("control-plane-image-namespace", "", "")
	install.Flags().String("control-plane-image-tag", "", "")
	root.AddCommand(install)

	r := check(t, root)
	require.Len(t, r.errors, 1, "only the case that passes a module namespace fails")
	assert.Contains(t, r.errors[0], "custom module namespace")
	assert.Contains(t, r.errors[0], "unknown flag: --"+installer.ModuleNamespaceFlag)
}

// TestAssertInstallContractFailsWithoutAnInstallCommand covers a plugin that has
// no install command.
func TestAssertInstallContractFailsWithoutAnInstallCommand(t *testing.T) {
	r := check(t, &cobra.Command{Use: "plugin"})
	require.NotEmpty(t, r.errors)
	assert.Contains(t, r.errors[0], "install")
}

// TestAssertInstallContractSetsTheInstallJobVariable covers the variable the job
// sets, which a command may read when it is set up.
func TestAssertInstallContractSetsTheInstallJobVariable(t *testing.T) {
	var seen string
	t.Run("check", func(t *testing.T) {
		AssertInstallContract(t, pluginRoot(nil))
		seen = os.Getenv(installer.ModuleInstallJobEnv)
	})
	assert.Equal(t, "true", seen, "the variable is set while the test runs")
	assert.Empty(t, os.Getenv(installer.ModuleInstallJobEnv), "and restored afterwards")
}
