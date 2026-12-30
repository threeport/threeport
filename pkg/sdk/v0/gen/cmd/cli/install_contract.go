package cli

import (
	"fmt"
	"path/filepath"
	"slices"

	. "github.com/dave/jennifer/jen"
	"github.com/iancoleman/strcase"

	cli "github.com/threeport/threeport/pkg/cli/v0"
	sdk "github.com/threeport/threeport/pkg/sdk/v0"
	"github.com/threeport/threeport/pkg/sdk/v0/gen"
	"github.com/threeport/threeport/pkg/sdk/v0/util"
)

// pluginContractPackage is the package with the check the generated test calls.
const pluginContractPackage = "github.com/threeport/threeport/pkg/plugincontract/v0"

// installContractTestFilepath returns the path of the generated install contract
// test for a module, relative to the module's root.
func installContractTestFilepath(sdkConfig *sdk.SdkConfig) string {
	return filepath.Join("cmd", strcase.ToSnake(sdkConfig.ModuleName), "cmd", "install_contract_gen_test.go")
}

// GenPluginInstallContractTest generates the test that the module's plugin
// accepts the arguments the control plane's install job passes it.  The control
// plane runs each module install as a Job from the plugin image, so a plugin that
// adds a required flag, or drops one the job passes, breaks installs on child
// control planes.  The test finds that without a cluster.  It is boilerplate, so
// it is regenerated on every run.  It calls rootCmd, which the generated root
// command and a scaffolded root.go both define, so it also covers a module that
// keeps its own install command.
func GenPluginInstallContractTest(gen *gen.Generator, sdkConfig *sdk.SdkConfig) error {
	f := NewFile("cmd")
	f.HeaderComment(sdk.HeaderCommentGenNoEdit)

	f.ImportAlias(pluginContractPackage, "plugincontract")

	f.Comment("TestInstallJobContract asserts the install command accepts the arguments the")
	f.Comment("control plane's module install job passes the plugin.  It fails when the")
	f.Comment("command adds a required flag or lacks a flag the job passes.")
	f.Func().Id("TestInstallJobContract").Params(
		Id("t").Op("*").Qual("testing", "T"),
	).Block(
		Qual(pluginContractPackage, "AssertInstallContract").Call(Id("t"), Id("rootCmd")),
	)

	// write code to file if not excluded by SDK config
	genFilepath := installContractTestFilepath(sdkConfig)
	if slices.Contains(sdkConfig.ExcludeFiles, genFilepath) {
		cli.Info(fmt.Sprintf("source code generation skipped for %s", genFilepath))
		return nil
	}
	if _, err := util.WriteCodeToFile(f, genFilepath, true); err != nil {
		return fmt.Errorf("failed to write generated code to file %s: %w", genFilepath, err)
	}
	cli.Info(fmt.Sprintf("source code for plugin install contract test written to %s", genFilepath))

	return nil
}
