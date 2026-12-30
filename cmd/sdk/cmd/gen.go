/*
Copyright © 2023 NAME HERE <EMAIL ADDRESS>
*/
package cmd

import (
	"fmt"
	"os"
	"path/filepath"
	"strings"

	"github.com/spf13/cobra"

	"github.com/threeport/threeport/internal/version"
	cli "github.com/threeport/threeport/pkg/cli/v0"
	sdk "github.com/threeport/threeport/pkg/sdk/v0"
	"github.com/threeport/threeport/pkg/sdk/v0/gen"
	sdkcmd "github.com/threeport/threeport/pkg/sdk/v0/gen/cmd"
	"github.com/threeport/threeport/pkg/sdk/v0/gen/internalpkg"
	sdkpkg "github.com/threeport/threeport/pkg/sdk/v0/gen/pkg"
	"github.com/threeport/threeport/pkg/sdk/v0/gen/root"
	sdkutil "github.com/threeport/threeport/pkg/sdk/v0/util"
)

var (
	genConfig string
	genCheck  bool
)

// genCmd represents the parent command for all codegen related operations
var genCmd = &cobra.Command{
	Use:   "gen",
	Short: "Generate source code for Threeport or its modules.",
	Long: `Generate source code for Threeport or its modules.

Once you have defined your data model for the API objects in 'pkg/api/', run this
command to generate the source code scaffolding and boilerplated for the project.

This command uses the SDK config and the source code you have defined for your API
objects to generate source code to produce components that can be compiled and
deployed.

After running this command add the functionality to your controllers in
'internal/[API object group name]/'.

With --check nothing is written.  The command generates in memory and exits
non-zero if:

  * a boilerplate file differs from what the SDK generates;
  * the SDK's version does not match the github.com/threeport/threeport version
    in go.mod, including pseudo-versions and Head builds;
  * a file in ExcludeFiles still carries the boilerplate header.

It also reports, without failing, scaffolding that differs from what the SDK
would scaffold today and how far each excluded file is from the generated
version.

See the Threeport SDK docs for more information: https://threeport.io/sdk/sdk-intro/
`,
	RunE: func(cmd *cobra.Command, args []string) error {
		// get SDK config
		sdkConfig, err := sdk.GetSdkConfig(genConfig)
		if err != nil {
			cli.Error("failed to get valid Threeport SDK config", err)
			os.Exit(1)
		}

		// a check generates in memory and writes nothing
		if genCheck {
			sdkutil.EnableCheck(sdkConfig.ExcludeFiles)
			defer sdkutil.DisableCheck()
			cli.SetQuiet(true)
		}

		// create gen config that will inform code generation based
		var generator gen.Generator
		if err := generator.New(sdkConfig); err != nil {
			cli.Error("failed to create new generator from SDK config for code generation", err)
			os.Exit(1)
		}

		// fail fast on invalid threeport-specific struct tags
		if err := generator.ValidateTags(); err != nil {
			cli.Error("invalid tags in API source", err)
			os.Exit(1)
		}

		// build source code at root of project
		if err := root.GenRoot(&generator, sdkConfig, genConfig); err != nil {
			cli.Error("failed to generate source code at prject root", err)
			os.Exit(1)
		}

		// build source code for internal packages
		if err := internalpkg.GenInternalPkg(&generator, sdkConfig); err != nil {
			cli.Error("failed to generate source code for internal package", err)
			os.Exit(1)
		}

		// build source code for cmd packages
		if err := sdkcmd.GenCmd(&generator, sdkConfig); err != nil {
			cli.Error("failed to generate source code for cmd package", err)
			os.Exit(1)
		}

		// build source code for pkg packages
		if err := sdkpkg.GenPkg(&generator, sdkConfig); err != nil {
			cli.Error("failed to generate source code for pkg package", err)
			os.Exit(1)
		}

		if genCheck {
			cli.SetQuiet(false)
			return finishCheck(&generator)
		}

		cli.Complete("source code generation complete")

		return nil
	},
}

// finishCheck reports what the check found and exits non-zero if it failed.
func finishCheck(generator *gen.Generator) error {
	report, err := sdkutil.FinishCheck()
	if err != nil {
		cli.Error("failed to complete the check", err)
		os.Exit(1)
	}

	// the SDK must match the Threeport version a module pins. Core has no pin
	if generator.Module {
		versionCheck, err := sdkutil.CheckModuleVersion("go.mod", version.Version, version.Commit)
		if err != nil {
			cli.Error("failed to check the SDK version against go.mod", err)
			os.Exit(1)
		}
		if versionCheck.Mismatch != "" {
			report.Failures = append(report.Failures, sdkutil.Finding{
				Path:    "go.mod",
				Message: versionCheck.Mismatch,
			})
		}
		if versionCheck.Warning != "" {
			cli.Warning(versionCheck.Warning)
		}
	}

	for _, ignored := range report.IgnoredExclusions {
		cli.Warning(fmt.Sprintf(
			"ExcludeFiles entry %q is ignored by gen, which overwrites the file: write it as %q",
			ignored, filepath.Clean(ignored),
		))
	}
	for _, scaffold := range report.Scaffolds {
		cli.Warning(fmt.Sprintf(
			"scaffolding differs from what the SDK scaffolds today: %s (+%d -%d lines)",
			scaffold.Path, scaffold.Added, scaffold.Removed,
		))
	}
	for _, excluded := range report.Excluded {
		switch {
		case excluded.NotCompared:
			cli.Info(fmt.Sprintf("excluded file %s: the SDK generated nothing to compare it with", excluded.Path))
		case excluded.Missing:
			cli.Info(fmt.Sprintf("excluded file %s: not on disk", excluded.Path))
		default:
			cli.Info(fmt.Sprintf(
				"excluded file %s differs from the generated version by +%d -%d lines",
				excluded.Path, excluded.Added, excluded.Removed,
			))
		}
	}

	if report.Failed() {
		for _, failure := range report.Failures {
			message := failure.Message
			if failure.Path != "" {
				message = failure.Path + ": " + message
			}
			cli.Error(message, nil)
		}
		cli.Error(fmt.Sprintf("check failed with %d problems", len(report.Failures)), nil)
		os.Exit(1)
	}

	cli.Complete("check passed: " + strings.TrimSpace(version.GetVersion()))

	return nil
}

func init() {
	RootCmd.AddCommand(genCmd)

	genCmd.Flags().StringVarP(
		&genConfig,
		"config", "c", "", "Path to file with Threeport SDK config.",
	)
	genCmd.MarkFlagRequired("config")
	genCmd.Flags().BoolVar(
		&genCheck,
		"check", false, "Generate in memory, write nothing and exit non-zero if the project has drifted from the SDK.",
	)
}
