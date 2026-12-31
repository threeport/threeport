package cli

import (
	"fmt"
	"go/ast"
	"go/parser"
	"go/token"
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

// uninstallCmdFilepath returns the path of the generated uninstall command for a
// module, relative to the module's root.
func uninstallCmdFilepath(sdkConfig *sdk.SdkConfig) string {
	return filepath.Join("cmd", strcase.ToSnake(sdkConfig.ModuleName), "cmd", "uninstall_gen.go")
}

// findOwnUninstallCmd returns the path of a file in the plugin's command package,
// other than the generated one, that defines uninstallCmd, or an empty string if
// there is none.  A module that wrote its own uninstall command before the SDK
// generated one has such a file, and it does not compile beside the generated
// command.
func findOwnUninstallCmd(sdkConfig *sdk.SdkConfig) (string, error) {
	genFilepath := uninstallCmdFilepath(sdkConfig)
	paths, err := filepath.Glob(filepath.Join(filepath.Dir(genFilepath), "*.go"))
	if err != nil {
		return "", fmt.Errorf("failed to list the plugin's commands: %w", err)
	}
	for _, path := range paths {
		if path == genFilepath {
			continue
		}
		parsed, err := parser.ParseFile(token.NewFileSet(), path, nil, parser.SkipObjectResolution)
		if err != nil {
			return "", fmt.Errorf("failed to parse %s: %w", path, err)
		}
		for _, decl := range parsed.Decls {
			genDecl, ok := decl.(*ast.GenDecl)
			if !ok || genDecl.Tok != token.VAR {
				continue
			}
			for _, spec := range genDecl.Specs {
				valueSpec, ok := spec.(*ast.ValueSpec)
				if ok && slices.ContainsFunc(valueSpec.Names, func(name *ast.Ident) bool {
					return name.Name == "uninstallCmd"
				}) {
					return path, nil
				}
			}
		}
	}

	return "", nil
}

// ownUninstallCmdWarning is the message for a module's own uninstall command that
// conflicts with the generated one.
func ownUninstallCmdWarning(path string, sdkConfig *sdk.SdkConfig) string {
	return fmt.Sprintf(
		"%s defines uninstallCmd, which conflicts with the generated %s. "+
			"Move the module's own steps into the PreUninstall and PostUninstall hooks, then delete it. "+
			"To keep it instead, add %s to ExcludeFiles",
		path,
		uninstallCmdFilepath(sdkConfig),
		uninstallCmdFilepath(sdkConfig),
	)
}

// GenPluginUninstallCmd generates the uninstall command for an extension
// module's tptctl plugin.  Like the install command it is boilerplate, and is
// regenerated on every run.
//
// A module that excludes the generated installer keeps its own, which has no
// uninstall for the command to call, so no command is generated for it.
func GenPluginUninstallCmd(gen *gen.Generator, sdkConfig *sdk.SdkConfig) error {
	genFilepath := uninstallCmdFilepath(sdkConfig)
	if slices.Contains(sdkConfig.ExcludeFiles, installerFilepath) {
		cli.Info(fmt.Sprintf(
			"source code generation skipped for %s because %s is in ExcludeFiles, and the command calls the generated installer",
			genFilepath, installerFilepath,
		))

		return nil
	}

	f := NewFile("cmd")
	f.HeaderComment(sdk.HeaderCommentGenNoEdit)

	installerPkg := fmt.Sprintf("%s/pkg/installer/v0", gen.ModulePath)

	f.ImportAlias("github.com/threeport/threeport/cmd/tptctl/cmd", "tptctl_cmd")
	f.ImportAlias("github.com/threeport/threeport/pkg/cli/v0", "cli")
	f.ImportAlias("github.com/threeport/threeport/pkg/client/v0", "client")
	f.ImportAlias("github.com/threeport/threeport/pkg/kube/v0", "kube")
	f.ImportAlias(installerPkg, "installer")

	f.Comment("uninstallKeepData is set by the uninstall command's flag of that name.")
	f.Var().Id("uninstallKeepData").Bool()
	f.Line()

	f.Comment("uninstallCmd represents the uninstall command")
	f.Var().Id("uninstallCmd").Op("=").Op("&").Qual("github.com/spf13/cobra", "Command").Values(Dict{
		Id("Use"): Lit("uninstall"),
		Id("Example"): Lit(fmt.Sprintf(
			"  tptctl %s uninstall",
			strcase.ToKebab(sdkConfig.ModuleName),
		)),
		Id("Short"): Lit(fmt.Sprintf(
			"Uninstall the %s module from a Threeport control plane",
			sdkConfig.ModuleName,
		)),
		Id("Long"): Lit(fmt.Sprintf(
			"Uninstall the %s module from a Threeport control plane.\n\n"+
				"Removes the module's API and controllers, its database tables, its Kubernetes namespace and its registration "+
				"with the control plane. The uninstall is refused while any of the module's objects exist, so delete those first. "+
				"If it is interrupted, run it again to finish. Until then the module can't be installed.",
			sdkConfig.ModuleName,
		)),
		Id("PreRun"):       Id("CommandPreRunFunc"),
		Id("SilenceUsage"): Lit(true),
		Id("Args"):         Qual("github.com/spf13/cobra", "NoArgs"),
		Id("Run"): Func().Params(Id("cmd").Op("*").Qual(
			"github.com/spf13/cobra",
			"Command",
		), Id("args").Index().String()).Block(slices.Concat(
			controlPlaneContext(),
			controlPlaneKubeClient(),
			[]Code{
				Comment("create installer.  It has the module's install hooks, and finds the"),
				Comment("namespace and install config the module was installed with"),
				Id("inst").Op(":=").Qual(installerPkg, "NewInstaller").Call(
					Id("dynamicInterface"), Id("restMapper"),
				),
				Id("inst").Dot("AuthEnabled").Op("=").Id("authEnabled"),
				Id("inst").Dot("ApiClient").Op("=").Id("apiClient"),
				Id("inst").Dot("ApiEndpoint").Op("=").Id("apiEndpoint"),
				Id("inst").Dot("ThreeportConfig").Op("=").Id("threeportConfig"),
				Id("inst").Dot("ControlPlaneName").Op("=").Id("requestedControlPlane"),
				Id("inst").Dot("KubernetesRuntimeInstance").Op("=").Op("&").Id("kubeRuntimes").Index(Lit(0)),
				Id("inst").Dot("KeepData").Op("=").Id("uninstallKeepData"),
				Line(),

				Comment("uninstall extension module"),
				If(
					Id("err").Op(":=").Id("inst").Dot(fmt.Sprintf(
						"Uninstall%sModule",
						strcase.ToCamel(sdkConfig.ModuleName),
					)).Call(), Id("err").Op("!=").Nil(),
				).Block(
					Qual("github.com/threeport/threeport/pkg/cli/v0", "Error").Call(
						Lit(fmt.Sprintf("failed to uninstall %s module", sdkConfig.ModuleName)), Id("err"),
					),
					Qual("os", "Exit").Call(Lit(1)),
				),
				Line(),

				Qual("github.com/threeport/threeport/pkg/cli/v0", "Complete").Call(
					Lit(fmt.Sprintf("%s module uninstalled", sdkConfig.ModuleName)),
				),
			},
		)...),
	})
	f.Line()

	f.Func().Id("init").Params().Block(
		Id("rootCmd").Dot("AddCommand").Call(Id("uninstallCmd")),
		Line(),
		Id("uninstallCmd").Dot("Flags").Call().Dot("BoolVar").Call(
			Line().Op("&").Id("uninstallKeepData"),
			Line().Lit(installer.KeepDataFlag),
			Line().Lit(false),
			Line().Lit("If true, the module's tables stay in the control plane database, and a later install uses them."),
			Line(),
		),
	)

	// write code to file if not excluded by SDK config
	if util.IsExcluded(sdkConfig.ExcludeFiles, genFilepath) {
		cli.Info(fmt.Sprintf("source code generation skipped for %s", genFilepath))

		return nil
	}
	if _, err := util.WriteCodeToFile(f, genFilepath, true); err != nil {
		return fmt.Errorf("failed to write generated code to file %s: %w", genFilepath, err)
	}
	cli.Info(fmt.Sprintf("source code for plugin uninstall command written to %s", genFilepath))

	// tell the developer about a command of the module's own that now conflicts
	path, err := findOwnUninstallCmd(sdkConfig)
	switch {
	case err != nil:
		cli.Warning(err.Error())
	case path != "" && !slices.Contains(sdkConfig.ExcludeFiles, genFilepath):
		cli.Warning(ownUninstallCmdWarning(path, sdkConfig))
	}

	return nil
}
