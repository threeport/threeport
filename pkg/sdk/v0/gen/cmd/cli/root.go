package cli

import (
	"fmt"
	"go/ast"
	"go/parser"
	"go/token"
	"os"
	"path/filepath"
	"slices"

	. "github.com/dave/jennifer/jen"
	"github.com/iancoleman/strcase"

	cli "github.com/threeport/threeport/pkg/cli/v0"
	sdk "github.com/threeport/threeport/pkg/sdk/v0"
	"github.com/threeport/threeport/pkg/sdk/v0/gen"
	"github.com/threeport/threeport/pkg/sdk/v0/util"
	installer "github.com/threeport/threeport/pkg/threeport-installer/v0"
)

// rootCmdFilepath returns the path of the generated root command for a module,
// relative to the module's root.
func rootCmdFilepath(sdkConfig *sdk.SdkConfig) string {
	return filepath.Join("cmd", strcase.ToSnake(sdkConfig.ModuleName), "cmd", "root_gen.go")
}

// scaffoldedRootCmdFilepath returns the path of the root command that older SDK
// versions scaffolded for a module, relative to the module's root.
func scaffoldedRootCmdFilepath(sdkConfig *sdk.SdkConfig) string {
	return filepath.Join("cmd", strcase.ToSnake(sdkConfig.ModuleName), "cmd", "root.go")
}

// findScaffoldedRootCmd returns the path of a scaffolded root.go that defines
// rootCmd or Execute, or an empty string if the module has none. Such a file
// declares the same identifiers as the generated root_gen.go, so the module does
// not compile until it is deleted. A root.go that defines neither is the
// module's own code and is left alone.
func findScaffoldedRootCmd(sdkConfig *sdk.SdkConfig) (string, error) {
	path := scaffoldedRootCmdFilepath(sdkConfig)
	if _, err := os.Stat(path); err != nil {
		if os.IsNotExist(err) {
			return "", nil
		}
		return "", fmt.Errorf("failed to check for %s: %w", path, err)
	}

	// parse rather than search the text so a comment that mentions rootCmd does
	// not count
	parsed, err := parser.ParseFile(token.NewFileSet(), path, nil, parser.SkipObjectResolution)
	if err != nil {
		return "", fmt.Errorf("failed to parse %s: %w", path, err)
	}
	for _, decl := range parsed.Decls {
		switch d := decl.(type) {
		case *ast.FuncDecl:
			// a method named Execute does not clash with the package function
			if d.Recv == nil && d.Name.Name == "Execute" {
				return path, nil
			}
		case *ast.GenDecl:
			if d.Tok != token.VAR {
				continue
			}
			for _, spec := range d.Specs {
				valueSpec, ok := spec.(*ast.ValueSpec)
				if !ok {
					continue
				}
				for _, name := range valueSpec.Names {
					if name.Name == "rootCmd" {
						return path, nil
					}
				}
			}
		}
	}

	return "", nil
}

// scaffoldedRootCmdWarning is the message for a scaffolded root.go that
// conflicts with the generated root command.
func scaffoldedRootCmdWarning(path string, sdkConfig *sdk.SdkConfig) string {
	return fmt.Sprintf(
		"%s is a scaffolded root command that conflicts with the generated %s: "+
			"the generated file defines rootCmd and Execute, which this one also defines. "+
			"Move any module code that is not the root command into other files, "+
			"then delete %s",
		path,
		rootCmdFilepath(sdkConfig),
		path,
	)
}

// legacyRootCmdExclusionMessage is the message for a module that excludes the
// scaffolded root.go from generation. Before the root command became
// boilerplate, that kept the module's own root command, so it still does:
// generating root_gen.go beside it would define rootCmd twice.
func legacyRootCmdExclusionMessage(sdkConfig *sdk.SdkConfig) string {
	return fmt.Sprintf(
		"source code generation skipped for %s because %s is in ExcludeFiles, "+
			"which keeps the module's own root command. "+
			"That root command must call kube.AuthenticateToGkeAsOperator() unless the %s "+
			"environment variable is set, and must declare -i/--control-plane-name as a "+
			"persistent flag, which newly generated commands no longer declare. "+
			"To use the generated root command, remove %s from ExcludeFiles, "+
			"move any module code that is not the root command into other files and delete %s",
		rootCmdFilepath(sdkConfig),
		scaffoldedRootCmdFilepath(sdkConfig),
		installer.ModuleInstallJobEnv,
		scaffoldedRootCmdFilepath(sdkConfig),
		scaffoldedRootCmdFilepath(sdkConfig),
	)
}

// reportScaffoldedRootCmd warns about a scaffolded root.go that defines rootCmd
// or Execute. The root command is boilerplate now, so the old file conflicts
// with root_gen.go.
func reportScaffoldedRootCmd(sdkConfig *sdk.SdkConfig) error {
	path, err := findScaffoldedRootCmd(sdkConfig)
	if err != nil {
		return err
	}
	if path == "" {
		return nil
	}
	cli.Warning(scaffoldedRootCmdWarning(path, sdkConfig))

	return nil
}

// staleGeneratedRootCmdWarning is the message for a root_gen.go left over from
// before a module excluded root.go from generation. The module keeps its own
// root command in root.go, which defines the same identifiers.
func staleGeneratedRootCmdWarning(path string, sdkConfig *sdk.SdkConfig) string {
	return fmt.Sprintf(
		"%s is a stale generated root command that conflicts with the module's own %s, "+
			"which is kept because it is in ExcludeFiles: both define rootCmd or Execute. "+
			"Delete %s",
		path,
		scaffoldedRootCmdFilepath(sdkConfig),
		path,
	)
}

// reportStaleGeneratedRootCmd warns about a root_gen.go that is still on disk
// beside a root.go that defines rootCmd or Execute. The module excludes root.go
// from generation, so the SDK writes no new root_gen.go, but one from an earlier
// run clashes with root.go and the module does not compile until it is deleted.
// A root_gen.go the module maintains itself is listed in ExcludeFiles and never
// reaches here.
func reportStaleGeneratedRootCmd(sdkConfig *sdk.SdkConfig) error {
	genPath := rootCmdFilepath(sdkConfig)
	if _, err := os.Stat(genPath); err != nil {
		if os.IsNotExist(err) {
			return nil
		}
		return fmt.Errorf("failed to check for %s: %w", genPath, err)
	}

	// only a root.go that defines the same identifiers clashes
	path, err := findScaffoldedRootCmd(sdkConfig)
	if err != nil {
		return err
	}
	if path == "" {
		return nil
	}
	cli.Warning(staleGeneratedRootCmdWarning(genPath, sdkConfig))

	return nil
}

// GenPluginRootCmd generates the root command for an extension's tptctl plugin.
// The command is boilerplate: it is regenerated on every run so fixes to it
// reach every module. It is written to root_gen.go. A scaffolded root.go from an
// earlier SDK version is reported, not removed. Each of the module's commands
// registers itself on rootCmd in its own file.
func GenPluginRootCmd(gen *gen.Generator, sdkConfig *sdk.SdkConfig) error {
	f := NewFile("cmd")
	f.HeaderComment(sdk.HeaderCommentGenNoEdit)

	f.ImportAlias("github.com/threeport/threeport/pkg/cli/v0", "cli")
	f.ImportAlias("github.com/threeport/threeport/pkg/kube/v0", "kube")
	f.ImportAlias("github.com/threeport/threeport/pkg/threeport-installer/v0", "installer")

	commandLit := strcase.ToKebab(sdkConfig.ModuleName)

	f.Var().Id("cliArgs").Op("=").Op("&").Qual(
		"github.com/threeport/threeport/pkg/cli/v0",
		"GenesisControlPlaneCLIArgs",
	).Values()
	f.Line()

	f.Comment(fmt.Sprintf(
		"rootCmd represents the %s command which is the root command for",
		commandLit,
	))
	f.Comment(fmt.Sprintf(
		"the %s plugin.",
		sdkConfig.ModuleName,
	))
	f.Var().Id("rootCmd").Op("=").Op("&").Qual(
		"github.com/spf13/cobra",
		"Command",
	).Values(Dict{
		Id("Use"): Lit(strcase.ToKebab(sdkConfig.ModuleName)),
		Id("Short"): Lit(fmt.Sprintf(
			"Manage the %s Threeport module",
			sdkConfig.ModuleName,
		)),
		Id("Long"): Lit(fmt.Sprintf(
			"Manage the %s Threeport module",
			sdkConfig.ModuleName,
		)),
	})
	f.Line()

	f.Comment("Execute adds all child commands to the root command and sets flags appropriately.")
	f.Comment("It is called by main.main() and only needs to happen once.")
	f.Func().Id("Execute").Params().Block(
		Comment("the plugin is run by a person, who acts on GKE clusters as themselves."),
		Comment("The install job runs as the control plane's controller instead, so it must"),
		Comment("not declare itself an operator."),
		If(
			Qual("os", "Getenv").Call(Qual(
				"github.com/threeport/threeport/pkg/threeport-installer/v0",
				"ModuleInstallJobEnv",
			)).Op("==").Lit(""),
		).Block(
			Qual("github.com/threeport/threeport/pkg/kube/v0", "AuthenticateToGkeAsOperator").Call(),
		),
		Line(),

		If(
			Err().Op(":=").Id("rootCmd").Dot("Execute").Call(),
			Err().Op("!=").Nil(),
		).Block(
			Id("cli").Dot("Error").Call(Lit(""), Err()),
			Qual("os", "Exit").Call(Lit(1)),
		),
	)
	f.Line()

	f.Func().Id("init").Params().Block(
		Id("rootCmd").Dot("PersistentFlags").Call().Dot("StringVar").Call(
			Line().Op("&").Id("cliArgs").Dot("CfgFile"),
			Lit("threeport-config"),
			Lit(""),
			Lit("Path to config file (default is $HOME/.threeport/config.yaml). Can also be set with environment variable THREEPORT_CONFIG"),
			Line(),
		),
		Id("rootCmd").Dot("PersistentFlags").Call().Dot("StringVar").Call(
			Line().Op("&").Id("cliArgs").Dot("ProviderConfigDir"),
			Lit("provider-config"),
			Lit(""),
			Lit("Path to infra provider config directory (default is $HOME/.threeport/)."),
			Line(),
		),
		Id("rootCmd").Dot("PersistentFlags").Call().Dot("StringVarP").Call(
			Line().Op("&").Id("cliArgs").Dot("ControlPlaneName"),
			Lit("control-plane-name"),
			Lit("i"),
			Lit(""),
			Lit("Optional. Name of control plane. Will default to current control plane if not provided."),
			Line(),
		),
		Qual("github.com/spf13/cobra", "OnInitialize").Call(
			Func().Params().Block(
				Id("cli").Dot("InitArgs").Call(Id("cliArgs")),
			),
		),
	)
	f.Line()

	f.Comment("CommandPreRunFunc is a function that is called before the command is executed.")
	f.Comment("It initializes the config and the command context.")
	f.Func().Id("CommandPreRunFunc").Params(
		Id("cmd").Op("*").Qual("github.com/spf13/cobra", "Command"),
		Id("args").Index().String(),
	).Block(
		Id("cli").Dot("InitConfig").Call(Id("cmd"), Id("cliArgs").Dot("CfgFile")),
		Line(),

		If(
			Err().Op(":=").Id("initializeCommandContext").Call(Id("cmd")),
			Err().Op("!=").Nil(),
		).Block(
			Id("cli").Dot("Error").Call(Lit("could not initialize command in pre run:"), Err()),
			Qual("os", "Exit").Call(Lit(1)),
		),
	)
	f.Line()

	f.Comment("initializeCommandContext initializes the command context.")
	f.Func().Id("initializeCommandContext").Params(
		Id("cmd").Op("*").Qual("github.com/spf13/cobra", "Command"),
	).Params(
		Error(),
	).Block(
		Comment("get threeport config and extract threeport API endpoint"),
		List(
			Id("threeportConfig"),
			Id("requestedControlPlane"),
			Err(),
		).Op(":=").Qual(
			"github.com/threeport/threeport/pkg/cli/v0",
			"GetThreeportConfig",
		).Call(Id("cliArgs").Dot("ControlPlaneName")),
		If(Err().Op("!=").Nil()).Block(
			Return(Qual("fmt", "Errorf").Call(Lit("failed to get threeport config: %w"), Err())),
		),
		Line(),

		Id("apiEndpoint").Op(",").Err().Op(":=").Id("threeportConfig").Dot("GetThreeportAPIEndpoint").Call(Id("requestedControlPlane")),
		If(Err().Op("!=").Nil()).Block(
			Return(Qual("fmt", "Errorf").Call(Lit("failed to get threeport API endpoint from config: %w"), Err())),
		),
		Line(),

		Id("apiClient").Op(",").Err().Op(":=").Id("threeportConfig").Dot("GetHTTPClient").Call(Id("requestedControlPlane")),
		If(Err().Op("!=").Nil()).Block(
			Return(Qual("fmt", "Errorf").Call(Lit("failed to create threeport API client: %w"), Err())),
		),
		Line(),

		Id("ctx").Op(":=").Qual("context", "WithValue").Call(
			Id("cmd").Dot("Context").Call(),
			Lit("apiClient"),
			Id("apiClient"),
		),
		Id("ctx").Op("=").Qual("context", "WithValue").Call(Id("ctx"), Lit("config"), Id("threeportConfig")),
		Id("ctx").Op("=").Qual("context", "WithValue").Call(Id("ctx"), Lit("apiEndpoint"), Id("apiEndpoint")),
		Id("ctx").Op("=").Qual("context", "WithValue").Call(Id("ctx"), Lit("requestedControlPlane"), Id("requestedControlPlane")),
		Id("cmd").Dot("SetContext").Call(Id("ctx")),
		Line(),

		Return(Nil()),
	)

	// write code to file if not excluded by SDK config
	genFilepath := rootCmdFilepath(sdkConfig)
	switch {
	case util.IsExcluded(sdkConfig.ExcludeFiles, genFilepath):
		cli.Info(fmt.Sprintf("source code generation skipped for %s", genFilepath))

		// a module that maintains its own root_gen.go still clashes with a
		// root.go that defines rootCmd. With no root_gen.go, root.go is the
		// module's only root command and there is nothing to report
		if _, err := os.Stat(genFilepath); err == nil {
			if err := reportScaffoldedRootCmd(sdkConfig); err != nil {
				cli.Warning(err.Error())
			}
		}
	case slices.Contains(sdkConfig.ExcludeFiles, scaffoldedRootCmdFilepath(sdkConfig)):
		// the module opted out of generating its root command before it was
		// boilerplate, so keep its own command and generate no second one
		cli.Info(legacyRootCmdExclusionMessage(sdkConfig))

		// a check measures how far the module's own command is from the
		// generated one
		if util.CheckEnabled() {
			if err := util.CheckJenFile(f, scaffoldedRootCmdFilepath(sdkConfig), false); err != nil {
				return err
			}
		}

		// a root_gen.go from before the exclusion still clashes with root.go. Tell
		// the developer, as the build fails on it otherwise with no hint why
		if err := reportStaleGeneratedRootCmd(sdkConfig); err != nil {
			cli.Warning(err.Error())
		}
	default:
		if _, err := util.WriteCodeToFile(f, genFilepath, true); err != nil {
			return fmt.Errorf("failed to write generated code to file %s: %w", genFilepath, err)
		}
		cli.Info(fmt.Sprintf("source code for plugin root command written to %s", genFilepath))

		// tell the developer about a root.go that now conflicts. Only when the
		// generated command was written: otherwise root.go is the module's only
		// root command and deleting it would remove that
		if err := reportScaffoldedRootCmd(sdkConfig); err != nil {
			cli.Warning(err.Error())
		}

		// a check reports how far an outdated scaffold is from the command the
		// SDK generates now
		if util.CheckEnabled() {
			path, err := findScaffoldedRootCmd(sdkConfig)
			if err != nil {
				return err
			}
			if path != "" {
				if err := util.CheckJenFile(f, path, false); err != nil {
					return err
				}
			}
		}
	}

	return nil
}
