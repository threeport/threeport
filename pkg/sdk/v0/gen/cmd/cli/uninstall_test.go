package cli

import (
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"

	sdk "github.com/threeport/threeport/pkg/sdk/v0"
	"github.com/threeport/threeport/pkg/sdk/v0/gen"
	"github.com/threeport/threeport/pkg/sdk/v0/util"
)

var uninstallGenPath = filepath.Join("cmd", "test_module", "cmd", "uninstall_gen.go")

// generateUninstallCmd generates the uninstall command for a module that excludes
// the given files, in a scratch directory it makes the working directory.
func generateUninstallCmd(t *testing.T, excludeFiles ...string) *sdk.SdkConfig {
	t.Helper()
	t.Chdir(t.TempDir())

	sdkConfig := &sdk.SdkConfig{ModuleName: "TestModule", ApiNamespace: "example.com", ExcludeFiles: excludeFiles}
	require.NoError(t, GenPluginUninstallCmd(&gen.Generator{ModulePath: "example.com/testmodule"}, sdkConfig))

	return sdkConfig
}

func TestGenPluginUninstallCmd(t *testing.T) {
	generateUninstallCmd(t)
	generated, err := os.ReadFile(uninstallGenPath)
	require.NoError(t, err)
	source := string(generated)

	assert.Contains(t, source, sdk.HeaderCommentGenNoEdit)
	assert.Contains(t, source, `"  tptctl test-module uninstall"`)
	assert.Regexp(t, `PreRun:\s+CommandPreRunFunc,`, source, "the plugin's own function reads --threeport-config")
	assert.Contains(t, source, `"keep-data"`)
	assert.Contains(t, source, "inst.KeepData = uninstallKeepData")
	assert.Contains(t, source, "inst.UninstallTestModuleModule()")
	assert.Contains(t, source, "rootCmd.AddCommand(uninstallCmd)")

	// a namespace flag would let a user point the uninstall at another module's
	assert.NotContains(t, source, "module-namespace")

	// the hooks are given what an install gives them
	for _, field := range []string{"ThreeportConfig", "ControlPlaneName", "KubernetesRuntimeInstance", "ApiClient", "ApiEndpoint", "AuthEnabled"} {
		assert.Contains(t, source, "inst."+field+" = ")
	}
}

// TestNoUninstallCmdForAnExcludedInstaller covers a module that keeps its own
// installer, which has no uninstall method: a command would not compile.
func TestNoUninstallCmdForAnExcludedInstaller(t *testing.T) {
	sdkConfig := generateUninstallCmd(t, installerFilepath)
	assert.NoFileExists(t, uninstallGenPath)

	// and a check doesn't ask for it
	util.EnableCheck(sdkConfig.ExcludeFiles)
	t.Cleanup(util.DisableCheck)
	require.NoError(t, GenPluginUninstallCmd(&gen.Generator{ModulePath: "example.com/testmodule"}, sdkConfig))
	report, err := util.FinishCheck()
	require.NoError(t, err)
	assert.False(t, report.Failed(), "%+v", report.Failures)
}

func TestAnExcludedUninstallCmdIsNotWritten(t *testing.T) {
	generateUninstallCmd(t, uninstallGenPath)
	assert.NoFileExists(t, uninstallGenPath)
}

func TestCheckUninstallCmd(t *testing.T) {
	check := func(t *testing.T, sdkConfig *sdk.SdkConfig) util.CheckReport {
		t.Helper()
		util.EnableCheck(sdkConfig.ExcludeFiles)
		t.Cleanup(util.DisableCheck)
		require.NoError(t, GenPluginUninstallCmd(&gen.Generator{ModulePath: "example.com/testmodule"}, sdkConfig))
		report, err := util.FinishCheck()
		require.NoError(t, err)

		return report
	}

	t.Run("freshly generated", func(t *testing.T) {
		report := check(t, generateUninstallCmd(t))
		assert.False(t, report.Failed(), "%+v", report.Failures)
	})
	t.Run("missing", func(t *testing.T) {
		sdkConfig := generateUninstallCmd(t)
		require.NoError(t, os.Remove(uninstallGenPath))
		report := check(t, sdkConfig)
		require.True(t, report.Failed())
		assert.Equal(t, uninstallGenPath, report.Failures[0].Path)
		assert.NoFileExists(t, uninstallGenPath, "a check must not write the file")
	})
}

// TestFindOwnUninstallCmd covers a module that wrote an uninstall command before
// the SDK generated one.
func TestFindOwnUninstallCmd(t *testing.T) {
	sdkConfig := generateUninstallCmd(t)
	found, err := findOwnUninstallCmd(sdkConfig)
	require.NoError(t, err)
	assert.Empty(t, found, "the generated command is not a conflict")

	own := filepath.Join(filepath.Dir(uninstallGenPath), "remove.go")
	require.NoError(t, os.WriteFile(own, []byte("package cmd\n\n// uninstallCmd is elsewhere\nvar other = 1\n"), 0600))
	found, err = findOwnUninstallCmd(sdkConfig)
	require.NoError(t, err)
	assert.Empty(t, found, "a comment is not a definition")

	require.NoError(t, os.WriteFile(own, []byte("package cmd\n\nvar uninstallCmd = 1\n"), 0600))
	found, err = findOwnUninstallCmd(sdkConfig)
	require.NoError(t, err)
	assert.Equal(t, own, found)
	warning := ownUninstallCmdWarning(found, sdkConfig)
	assert.True(t, strings.Contains(warning, own) && strings.Contains(warning, uninstallGenPath), warning)
}
