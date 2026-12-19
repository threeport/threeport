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
)

var installContractPath = filepath.Join("cmd", "testmodule", "cmd", "install_contract_gen_test.go")

// generateInstallContractTest generates the contract test for a module called
// testmodule in a scratch directory, which it makes the working directory.
func generateInstallContractTest(t *testing.T, sdkConfig *sdk.SdkConfig) {
	t.Helper()
	t.Chdir(t.TempDir())

	require.NoError(t, GenPluginInstallContractTest(&gen.Generator{ModulePath: "example.com/testmodule"}, sdkConfig))
}

func testModuleConfig(exclude ...string) *sdk.SdkConfig {
	return &sdk.SdkConfig{ModuleName: "testmodule", ApiNamespace: "example.com", ExcludeFiles: exclude}
}

// TestInstallContractTestIsBoilerplate covers where the test lands, how it is
// marked and that it checks the module's own root command with the shared check.
func TestInstallContractTestIsBoilerplate(t *testing.T) {
	generateInstallContractTest(t, testModuleConfig())

	src, err := os.ReadFile(installContractPath)
	require.NoError(t, err)
	text := string(src)

	assert.True(t, strings.HasPrefix(text, "// "+sdk.HeaderCommentGenNoEdit), "the test must be marked as boilerplate")
	assert.Contains(t, text, "package cmd")
	assert.Contains(t, text, "func TestInstallJobContract(t *testing.T)")
	assert.Regexp(t, `plugincontract\.AssertInstallContract\(t, rootCmd\)`, text)
	assert.Contains(t, text, `plugincontract "github.com/threeport/threeport/pkg/plugincontract/v0"`)
}

// TestInstallContractTestIsRegeneratedOverEdits covers boilerplate semantics: a
// run of the generator replaces whatever is in the file.
func TestInstallContractTestIsRegeneratedOverEdits(t *testing.T) {
	sdkConfig := testModuleConfig()
	generateInstallContractTest(t, sdkConfig)
	require.NoError(t, os.WriteFile(installContractPath, []byte("package cmd // hand edit\n"), 0600))

	require.NoError(t, GenPluginInstallContractTest(&gen.Generator{ModulePath: "example.com/testmodule"}, sdkConfig))

	src, err := os.ReadFile(installContractPath)
	require.NoError(t, err)
	assert.NotContains(t, string(src), "hand edit")
	assert.Contains(t, string(src), "AssertInstallContract")
}

// TestInstallContractTestHonorsExcludeFiles covers a module that maintains its
// own contract test.
func TestInstallContractTestHonorsExcludeFiles(t *testing.T) {
	generateInstallContractTest(t, testModuleConfig(installContractPath))

	_, err := os.Stat(installContractPath)
	assert.ErrorIs(t, err, os.ErrNotExist)
}

// TestInstallContractTestStillCoversAModuleWithItsOwnInstallCommand covers a
// module that keeps its own install.go: that command is where the contract is
// most likely to break, so it is checked too.
func TestInstallContractTestStillCoversAModuleWithItsOwnInstallCommand(t *testing.T) {
	generateInstallContractTest(t, testModuleConfig(installPath))

	_, err := os.Stat(installContractPath)
	assert.NoError(t, err)
}
