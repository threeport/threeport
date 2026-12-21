package cli

import (
	"os"
	"testing"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"

	sdk "github.com/threeport/threeport/pkg/sdk/v0"
	"github.com/threeport/threeport/pkg/sdk/v0/gen"
	"github.com/threeport/threeport/pkg/sdk/v0/util"
)

// checkInstallCmd runs the install command generator in check mode.
func checkInstallCmd(t *testing.T, sdkConfig *sdk.SdkConfig) util.CheckReport {
	t.Helper()
	util.EnableCheck(sdkConfig.ExcludeFiles)
	t.Cleanup(util.DisableCheck)

	require.NoError(t, GenPluginInstallCmd(&gen.Generator{ModulePath: "example.com/testmodule"}, sdkConfig))
	report, err := util.FinishCheck()
	require.NoError(t, err)

	return report
}

// TestCheckPassesOnAFreshlyGeneratedInstallCmd covers the check on a module
// that has just been generated.
func TestCheckPassesOnAFreshlyGeneratedInstallCmd(t *testing.T) {
	sdkConfig := generateInstallCmd(t)
	before, err := os.ReadFile(installGenPath)
	require.NoError(t, err)

	report := checkInstallCmd(t, sdkConfig)

	assert.False(t, report.Failed(), "%+v", report.Failures)
	assert.Empty(t, report.Scaffolds)
	assert.Empty(t, report.Excluded)
	after, err := os.ReadFile(installGenPath)
	require.NoError(t, err)
	assert.Equal(t, before, after, "a check must not touch the file")
}

// TestCheckFailsOnAnEditedInstallCmd covers hand edits to boilerplate.
func TestCheckFailsOnAnEditedInstallCmd(t *testing.T) {
	sdkConfig := generateInstallCmd(t)
	edited := []byte("// " + sdk.HeaderCommentGenNoEdit + "\n\npackage cmd // hand edit\n")
	require.NoError(t, os.WriteFile(installGenPath, edited, 0600))

	report := checkInstallCmd(t, sdkConfig)

	require.True(t, report.Failed())
	assert.Equal(t, installGenPath, report.Failures[0].Path)
	after, err := os.ReadFile(installGenPath)
	require.NoError(t, err)
	assert.Equal(t, edited, after, "a check must not repair the file")
}

// TestCheckReportsAnOutdatedInstallScaffold covers a module scaffolded by an
// SDK that wrote install.go: the check reports how far it is from the install
// command the SDK generates now, and does not fail on it.
func TestCheckReportsAnOutdatedInstallScaffold(t *testing.T) {
	sdkConfig := generateInstallCmd(t)
	old := "// " + sdk.HeaderCommentGenMod + "\n\npackage cmd\n\nimport \"github.com/spf13/cobra\"\n\nvar installCmd = &cobra.Command{Use: \"install\"}\n"
	require.NoError(t, os.WriteFile(installPath, []byte(old), 0600))

	report := checkInstallCmd(t, sdkConfig)

	assert.False(t, report.Failed(), "%+v", report.Failures)
	require.Len(t, report.Scaffolds, 1)
	assert.Equal(t, installPath, report.Scaffolds[0].Path)
	assert.Positive(t, report.Scaffolds[0].Added)
}

// TestCheckReportsAnExcludedInstaller covers a module that keeps its own
// install command: the check reports how far it is from the generated one, and
// does not fail on it.
func TestCheckReportsAnExcludedInstaller(t *testing.T) {
	t.Chdir(t.TempDir())
	sdkConfig := &sdk.SdkConfig{
		ModuleName:   "testmodule",
		ApiNamespace: "example.com",
		ExcludeFiles: []string{installPath},
	}
	require.NoError(t, os.MkdirAll("cmd/testmodule/cmd", 0755))
	require.NoError(t, os.WriteFile(installPath, []byte("// the module's own\n\npackage cmd\n\nvar installCmd = 1\n"), 0600))

	report := checkInstallCmd(t, sdkConfig)

	assert.False(t, report.Failed(), "%+v", report.Failures)
	require.Len(t, report.Excluded, 1)
	assert.Equal(t, installPath, report.Excluded[0].Path)
	assert.False(t, report.Excluded[0].NotCompared)
	assert.Positive(t, report.Excluded[0].Added)
	assert.NoFileExists(t, installGenPath, "a check must not write the generated command")
}

// TestCheckFailsOnAnExcludedInstallerWithTheBoilerplateHeader covers an
// install_gen.go the module excluded but never took over.
func TestCheckFailsOnAnExcludedInstallerWithTheBoilerplateHeader(t *testing.T) {
	sdkConfig := generateInstallCmd(t)
	sdkConfig.ExcludeFiles = []string{installGenPath}

	report := checkInstallCmd(t, sdkConfig)

	require.True(t, report.Failed())
	assert.Equal(t, installGenPath, report.Failures[0].Path)
}
