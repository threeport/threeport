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

// libPath is the Threeport installer library the generated command calls.
const libPath = "github.com/threeport/threeport/pkg/threeport-installer/v0"

// installerFilepath is the module's generated installer.  A module can exclude
// it to keep its own.
var installerFilepath = filepath.Join("pkg", "installer", "v0", "installer_gen.go")

// hookInput returns a statement that gives the installer something a module's
// install hooks need, or nothing when the module's installer is excluded from
// generation: its own copy has no field for it, and its hooks never run.
func hookInput(excludesInstaller bool, statement Code) Code {
	if excludesInstaller {
		return Null()
	}

	return statement
}

// hookOutput returns a statement that is only needed when the module's
// installer is excluded from generation.  There the install config is loaded and
// then unused, which Go doesn't allow of a variable.
func hookOutput(excludesInstaller bool, statement Code) Code {
	if excludesInstaller {
		return statement
	}

	return Null()
}

// installCmdFilepath returns the path of the generated install command for a
// module, relative to the module's root.
func installCmdFilepath(sdkConfig *sdk.SdkConfig) string {
	return filepath.Join("cmd", strcase.ToSnake(sdkConfig.ModuleName), "cmd", "install_gen.go")
}

// scaffoldedInstallCmdFilepath returns the path of the install command that
// older SDK versions scaffolded for a module, relative to the module's root.
func scaffoldedInstallCmdFilepath(sdkConfig *sdk.SdkConfig) string {
	return filepath.Join("cmd", strcase.ToSnake(sdkConfig.ModuleName), "cmd", "install.go")
}

// findScaffoldedInstallCmd returns the path of a scaffolded install.go that
// defines installCmd, or an empty string if the module has none. Such a file
// declares the same identifiers as the generated install_gen.go, so the module
// does not compile until it is deleted. An install.go that does not define
// installCmd is the module's own code and is left alone.
func findScaffoldedInstallCmd(sdkConfig *sdk.SdkConfig) (string, error) {
	path := scaffoldedInstallCmdFilepath(sdkConfig)
	if _, err := os.Stat(path); err != nil {
		if os.IsNotExist(err) {
			return "", nil
		}
		return "", fmt.Errorf("failed to check for %s: %w", path, err)
	}

	// parse rather than search the text so a comment that mentions installCmd
	// does not count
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
			if !ok {
				continue
			}
			for _, name := range valueSpec.Names {
				if name.Name == "installCmd" {
					return path, nil
				}
			}
		}
	}

	return "", nil
}

// scaffoldedInstallCmdWarning is the message for a scaffolded install.go that
// conflicts with the generated install command.
func scaffoldedInstallCmdWarning(path string, sdkConfig *sdk.SdkConfig) string {
	return fmt.Sprintf(
		"%s is a scaffolded install command that conflicts with the generated %s: "+
			"both define installCmd and the install flags. "+
			"Move any module flags into install hooks, then delete %s",
		path,
		installCmdFilepath(sdkConfig),
		path,
	)
}

// legacyInstallCmdExclusionMessage is the message for a module that excludes the
// scaffolded install.go from generation. Before the install command became
// boilerplate, that kept the module's own install command, so it still does:
// generating install_gen.go beside it would define installCmd twice.
func legacyInstallCmdExclusionMessage(sdkConfig *sdk.SdkConfig) string {
	return fmt.Sprintf(
		"source code generation skipped for %s because %s is in ExcludeFiles, "+
			"which keeps the module's own install command. "+
			"To use the generated install command, remove %s from ExcludeFiles, "+
			"move any module flags into install hooks and delete %s",
		installCmdFilepath(sdkConfig),
		scaffoldedInstallCmdFilepath(sdkConfig),
		scaffoldedInstallCmdFilepath(sdkConfig),
		scaffoldedInstallCmdFilepath(sdkConfig),
	)
}

// reportScaffoldedInstallCmd warns about a scaffolded install.go that defines
// installCmd. The install command is boilerplate now, so the old file conflicts
// with install_gen.go.
func reportScaffoldedInstallCmd(sdkConfig *sdk.SdkConfig) error {
	path, err := findScaffoldedInstallCmd(sdkConfig)
	if err != nil {
		return err
	}
	if path == "" {
		return nil
	}
	cli.Warning(scaffoldedInstallCmdWarning(path, sdkConfig))

	return nil
}

// staleGeneratedInstallCmdWarning is the message for an install_gen.go left over
// from before a module excluded install.go from generation. The module keeps its
// own install command in install.go, which defines the same identifiers.
func staleGeneratedInstallCmdWarning(path string, sdkConfig *sdk.SdkConfig) string {
	return fmt.Sprintf(
		"%s is a stale generated install command that conflicts with the module's own %s, "+
			"which is kept because it is in ExcludeFiles: both define installCmd. "+
			"Delete %s",
		path,
		scaffoldedInstallCmdFilepath(sdkConfig),
		path,
	)
}

// reportStaleGeneratedInstallCmd warns about an install_gen.go that is still on
// disk beside an install.go that defines installCmd. The module excludes
// install.go from generation, so the SDK writes no new install_gen.go, but one
// from an earlier run clashes with install.go and the module does not compile
// until it is deleted. An install_gen.go the module maintains itself is listed in
// ExcludeFiles and never reaches here.
func reportStaleGeneratedInstallCmd(sdkConfig *sdk.SdkConfig) error {
	genPath := installCmdFilepath(sdkConfig)
	if _, err := os.Stat(genPath); err != nil {
		if os.IsNotExist(err) {
			return nil
		}
		return fmt.Errorf("failed to check for %s: %w", genPath, err)
	}

	// only an install.go that defines the same identifier clashes
	path, err := findScaffoldedInstallCmd(sdkConfig)
	if err != nil {
		return err
	}
	if path == "" {
		return nil
	}
	cli.Warning(staleGeneratedInstallCmdWarning(genPath, sdkConfig))

	return nil
}

// GenPluginInstallCmd generates the install command for an extension module's tptctl
// plugin. The command is boilerplate: it is regenerated on every run so fixes to
// it reach every module. It is written to install_gen.go. A scaffolded
// install.go from an earlier SDK version is reported, not removed.
func GenPluginInstallCmd(gen *gen.Generator, sdkConfig *sdk.SdkConfig) error {
	f := NewFile("cmd")
	f.HeaderComment(sdk.HeaderCommentGenNoEdit)

	installerPkg := fmt.Sprintf("%s/pkg/installer/v0", gen.ModulePath)

	// a module that excludes the generated installer keeps its own copy, which
	// has none of the fields the install hooks are given, and its hooks never
	// run.  Leave those assignments out so its plugin keeps compiling.
	excludesInstaller := slices.Contains(sdkConfig.ExcludeFiles, installerFilepath)
	moduleAPIName := fmt.Sprintf(
		"%s/%s-module-api",
		sdkConfig.ApiNamespace,
		strcase.ToKebab(sdkConfig.ModuleName),
	)

	f.ImportAlias("github.com/threeport/threeport/cmd/tptctl/cmd", "tptctl_cmd")
	f.ImportAlias("github.com/threeport/threeport/pkg/cli/v0", "cli")
	f.ImportAlias("github.com/threeport/threeport/pkg/client/v0", "client")
	f.ImportAlias("github.com/threeport/threeport/pkg/kube/v0", "kube")
	f.ImportAlias(installerPkg, "installer")
	f.ImportAlias(libPath, "tp_installer")

	f.Var().Defs(
		Id("debug").Bool(),
		Id("controlPlaneImageRepo").String(),
		Id("controlPlaneImageTag").String(),
		Id("childControlPlaneName").String(),
		Id("moduleNamespace").String(),
		Id("imagePullSecretFile").String(),
		Id("installConfigFile").String(),
	)

	// the hooks the install command and the installer share.  The command
	// registers the hooks' flags and fills their install config, and the
	// installer it builds holds the same hooks.  A module that excludes the
	// generated installer has none: its own installer doesn't have them
	var installHooks Code = Qual(installerPkg, "NewHooks").Call()
	if excludesInstaller {
		installHooks = Op("&").Qual(libPath, "ModuleInstallHooksBase").Values()
	}
	f.Comment("installHooks are the module's install hooks.")
	f.Var().Id("installHooks").Op("=").Add(installHooks)
	f.Comment("moduleFlags are the flags the module's install hooks added to the command.")
	f.Var().Id("moduleFlags").Op("*").Qual(libPath, "ModuleFlags")

	f.Comment("installCmd represents the install command")
	f.Var().Id("installCmd").Op("=").Op("&").Qual("github.com/spf13/cobra", "Command").Values(Dict{
		Id("Use"): Lit("install"),
		Id("Example"): Lit(fmt.Sprintf(
			"  tptctl %s install",
			strcase.ToKebab(sdkConfig.ModuleName),
		)),
		Id("Short"): Lit(fmt.Sprintf(
			"Install the %s module to an existing Threeport control plane",
			sdkConfig.ModuleName,
		)),
		Id("Long"): Lit(fmt.Sprintf(
			"Install the %s module to an existing Threeport control plane",
			sdkConfig.ModuleName,
		)),
		Id("PreRun"):       Id("CommandPreRunFunc"),
		Id("SilenceUsage"): Lit(true),
		Id("Run"): Func().Params(Id("cmd").Op("*").Qual(
			"github.com/spf13/cobra",
			"Command",
		), Id("args").Index().String()).Block(
			Id("apiClient").Op(",").Id("_").Op(",").Id("apiEndpoint").Op(",").Id("requestedControlPlane").Op(":=").Qual(
				"github.com/threeport/threeport/cmd/tptctl/cmd",
				"GetClientContext",
			).Call(Id("cmd")),
			Line(),

			Comment("get Kubernetes runtime instance for control plane"),
			Id("queryString").Op(":=").Lit("ThreeportControlPlaneHost=true"),
			Id("kubernetesRuntimeInstances").Op(",").Id("err").Op(":=").Qual(
				"github.com/threeport/threeport/pkg/client/v0",
				"GetKubernetesRuntimeInstancesByQueryString",
			).Call(
				Line().Id("apiClient"),
				Line().Id("apiEndpoint"),
				Line().Id("queryString"),
				Line(),
			),
			If(Id("err").Op("!=").Nil()).Block(
				Qual(
					"github.com/threeport/threeport/pkg/cli/v0",
					"Error",
				).Call(Lit("failed to get kubernetes runtime instances"), Id("err")),
				Qual("os", "Exit").Call(Lit(1)),
			),
			If(Len(Op("*").Id("kubernetesRuntimeInstances")).Op("!=").Lit(1)).Block(
				Qual("github.com/threeport/threeport/pkg/cli/v0", "Error").Call(
					Qual("fmt", "Sprintf").Call(
						Lit("found %d k8s runtime instances"), Len(Op("*").Id("kubernetesRuntimeInstances")),
					), Id("err"),
				),
				Qual("os", "Exit").Call(Lit(1)),
			),
			Id("kubeRuntimes").Op(":=").Op("*").Id("kubernetesRuntimeInstances"),
			Line(),

			Comment("get threeport config"),
			Id("threeportConfig").Op(",").Id("_").Op(",").Id("err").Op(":=").Qual(
				"github.com/threeport/threeport/pkg/cli/v0",
				"GetThreeportConfig",
			).Call(Id("requestedControlPlane")),
			If(Id("err").Op("!=").Nil()).Block(
				Qual(
					"github.com/threeport/threeport/pkg/cli/v0",
					"Error",
				).Call(Lit("failed to get threeport config"), Id("err")),
				Qual("os", "Exit").Call(Lit(1)),
			),
			Line(),

			Comment("get encryption key"),
			Id("encryptionKey").Op(",").Id("err").Op(":=").Id("threeportConfig").Dot("GetThreeportEncryptionKey").Call(
				Id("requestedControlPlane"),
			),
			If(Id("err").Op("!=").Nil()).Block(
				Qual(
					"github.com/threeport/threeport/pkg/cli/v0",
					"Error",
				).Call(Lit("failed to get Threeport API encryption key"), Id("err")),
				Qual("os", "Exit").Call(Lit(1)),
			),
			Line(),

			Comment("fill the module's install config from its defaults, then the install config"),
			Comment("file, then the module's flags.  A module with no install config rejects the file"),
			Id("installConfig").Op(",").Err().Op(":=").Qual(libPath, "LoadModuleInstallInputs").Call(
				Id("installHooks"), Id("installConfigFile"), Id("moduleFlags"),
			),
			If(Err().Op("!=").Nil()).Block(
				Qual(
					"github.com/threeport/threeport/pkg/cli/v0",
					"Error",
				).Call(Lit("failed to load install config"), Id("err")),
				Qual("os", "Exit").Call(Lit(1)),
			),
			hookOutput(excludesInstaller, Id("_").Op("=").Id("installConfig")),
			Line(),

			Comment("a delegated install doesn't carry the install config to the control plane's"),
			Comment("install job, so refuse it before anything is recorded and not drop it"),
			If(Id("installConfigFile").Op("!=").Lit("").Op("||").Id("moduleFlags").Dot("Changed").Call()).Block(
				List(Id("delegates"), Err()).Op(":=").Qual(
					"github.com/threeport/threeport/pkg/cli/v0",
					"InstallDelegates",
				).Call(
					Id("apiClient"), Id("apiEndpoint"), Id("childControlPlaneName"),
				),
				If(Err().Op("!=").Nil()).Block(
					Qual(
						"github.com/threeport/threeport/pkg/cli/v0",
						"Error",
					).Call(Lit("failed to install module"), Id("err")),
					Qual("os", "Exit").Call(Lit(1)),
				),
				If(Id("delegates")).Block(
					Qual(
						"github.com/threeport/threeport/pkg/cli/v0",
						"Error",
					).Call(
						Lit("failed to install module"),
						Qual("errors", "New").Call(Lit(
							"--"+installer.ModuleInputsFlag+" and module install flags can't be used with --child-control-plane-name yet: "+
								"the install config isn't passed to the control plane's install job",
						)),
					),
					Qual("os", "Exit").Call(Lit(1)),
				),
			),
			Line(),

			Comment("record the install on a child when this command is pointed at a parent"),
			List(Id("delegated"), Err()).Op(":=").Qual(
				"github.com/threeport/threeport/pkg/cli/v0",
				"InstallThroughController",
			).Call(
				Line().Id("apiClient"),
				Line().Id("apiEndpoint"),
				Line().Id("encryptionKey"),
				Line().Id("childControlPlaneName"),
				Line().Lit(moduleAPIName),
				Line().Id("controlPlaneImageRepo"),
				Line().Id("controlPlaneImageTag"),
				Line().Id("moduleNamespace"),
				Line(),
			),
			If(Err().Op("!=").Nil()).Block(
				Qual(
					"github.com/threeport/threeport/pkg/cli/v0",
					"Error",
				).Call(Lit("failed to install module"), Id("err")),
				Qual("os", "Exit").Call(Lit(1)),
			),
			If(Id("delegated")).Block(
				Qual(
					"github.com/threeport/threeport/pkg/cli/v0",
					"Complete",
				).Call(Lit("module install started")),
				Return(),
			),
			Line(),

			Comment("determine if auth is enabled on control plane"),
			List(Id("authEnabled"), Err()).Op(":=").Id("threeportConfig").Dot("GetThreeportAuthEnabled").Call(
				Id("requestedControlPlane"),
			),
			If(Err().Op("!=").Nil()).Block(
				Qual(
					"github.com/threeport/threeport/pkg/cli/v0",
					"Error",
				).Call(Lit("failed to determine if auth is enabled"), Id("err")),
				Qual("os", "Exit").Call(Lit(1)),
			),
			Line(),

			Comment("get Kubernetes client. The install job runs in the control plane's cluster, where the"),
			Comment("runtime's recorded API endpoint can be unreachable, such as a kind host address"),
			Id("dynamicInterface").Op(",").Id("restMapper").Op(",").Id("err").Op(":=").Qual(
				"github.com/threeport/threeport/pkg/kube/v0",
				"GetClient",
			).Call(
				Line().Op("&").Id("kubeRuntimes").Index(Lit(0)),
				Line().Qual("os", "Getenv").Call(Lit(installer.ModuleInstallJobEnv)).Op("!=").Lit(""),
				Line().Id("apiClient"),
				Line().Id("apiEndpoint"),
				Line().Id("encryptionKey"),
				Line(),
			),
			If(Id("err").Op("!=").Nil()).Block(
				Qual(
					"github.com/threeport/threeport/pkg/cli/v0",
					"Error",
				).Call(Lit("failed to get Kube client"), Id("err")),
				Qual("os", "Exit").Call(Lit(1)),
			),
			Line(),

			Comment("create installer"),
			Id("inst").Op(":=").Qual(installerPkg, "NewInstaller").Call(
				Id("dynamicInterface"), Id("restMapper"),
			),
			Id("inst").Dot("AuthEnabled").Op("=").Id("authEnabled"),
			Id("inst").Dot("ControlPlaneImageRepo").Op("=").Id("controlPlaneImageRepo"),
			Id("inst").Dot("ControlPlaneImageTag").Op("=").Id("controlPlaneImageTag"),
			Id("inst").Dot("Debug").Op("=").Id("debug"),
			Id("inst").Dot("ApiClient").Op("=").Id("apiClient"),
			Id("inst").Dot("ApiEndpoint").Op("=").Id("apiEndpoint"),
			Id("inst").Dot("ImagePullSecretFile").Op("=").Id("imagePullSecretFile"),
			hookInput(excludesInstaller, Comment("what the module's install hooks are given")),
			hookInput(excludesInstaller, Id("inst").Dot("ThreeportConfig").Op("=").Id("threeportConfig")),
			hookInput(excludesInstaller, Id("inst").Dot("ControlPlaneName").Op("=").Id("requestedControlPlane")),
			hookInput(excludesInstaller, Id("inst").Dot("KubernetesRuntimeInstance").Op("=").Op("&").Id("kubeRuntimes").Index(Lit(0))),
			hookInput(excludesInstaller, Id("inst").Dot("Hooks").Op("=").Id("installHooks")),
			hookInput(excludesInstaller, Id("inst").Dot("InstallConfig").Op("=").Id("installConfig")),
			Comment("use a module namespace when the flag names one"),
			If(Id("moduleNamespace").Op("!=").Lit("")).Block(
				Id("inst").Dot("ModuleNamespace").Op("=").Id("moduleNamespace"),
			),
			Line(),

			Comment("install extension module"),
			If(
				Id("err").Op(":=").Id("inst").Dot(fmt.Sprintf(
					"Install%sModule",
					strcase.ToCamel(sdkConfig.ModuleName),
				)).Call(), Id("err").Op("!=").Nil(),
			).Block(
				Qual(
					"github.com/threeport/threeport/pkg/cli/v0",
					"Error",
				).Call(
					Lit(fmt.Sprintf(
						"failed to install %s module",
						sdkConfig.ModuleName,
					)), Id("err"),
				),
				Qual("os", "Exit").Call(Lit(1)),
			),
			Line(),

			Qual(
				"github.com/threeport/threeport/pkg/cli/v0",
				"Complete",
			).Call(
				Lit(fmt.Sprintf(
					"%s module installed",
					sdkConfig.ModuleName,
				)),
			),
		),
	})
	f.Line()

	f.Func().Id("init").Params().Block(
		Id("rootCmd").Dot("AddCommand").Call(Id("installCmd")),
		Line(),
		Id("installCmd").Dot("Flags").Call().Dot("BoolVar").Call(
			Line().Op("&").Id("debug"),
			Line().Lit("debug"),
			Line().Lit(false),
			Line().Lit("If true, pod imagePullPolicy is set to Always so each rollout re-pulls the tag."),
			Line(),
		),
		Id("installCmd").Dot("Flags").Call().Dot("StringVarP").Call(
			Line().Op("&").Id("controlPlaneImageRepo"),
			Line().List(
				Lit("control-plane-image-namespace"),
				Lit("r"),
				Qual(installerPkg, "ReleaseImageNamespace"),
				Lit("Image namespace to pull threeport control plane images from."),
			),
			Line(),
		),
		Id("installCmd").Dot("Flags").Call().Dot("StringVarP").Call(
			Line().Op("&").Id("controlPlaneImageTag"),
			Line().List(
				Lit("control-plane-image-tag"),
				Lit("t"),
				Qual(
					fmt.Sprintf("%s/internal/version", gen.ModulePath),
					"GetVersion",
				).Call(),
				Lit("Image tag for threeport control plane images."),
			),
			Line(),
		),
		Id("installCmd").Dot("Flags").Call().Dot("StringVar").Call(
			Line().Op("&").Id("childControlPlaneName"),
			Line().List(
				Lit("child-control-plane-name"),
				Lit(""),
				Lit("Name of a child of the connected control plane to install on. Empty installs on the connected control plane."),
			),
			Line(),
		),
		Id("installCmd").Dot("Flags").Call().Dot("StringVar").Call(
			Line().Op("&").Id("moduleNamespace"),
			Line().List(
				Lit(installer.ModuleNamespaceFlag),
				Lit(""),
				Lit("Kubernetes namespace to install the module into. Empty uses threeport- followed by the module name."),
			),
			Line(),
		),
		Id("installCmd").Dot("Flags").Call().Dot("StringVar").Call(
			Line().Op("&").Id("imagePullSecretFile"),
			Line().List(
				Lit("image-pull-secret-file"),
				Lit(""),
				Lit("Path to a docker config JSON file. When set, a dockerconfigjson Secret is created and referenced from each component's imagePullSecrets so the kubelet can pull from a private registry."),
			),
			Line(),
		),
		Id("installCmd").Dot("Flags").Call().Dot("StringVar").Call(
			Line().Op("&").Id("installConfigFile"),
			Line().List(
				Lit(installer.ModuleInputsFlag),
				Lit(""),
				Lit("Path to a YAML file of the module's install config. Module flags override what the file sets."),
			),
			Line(),
		),
		Line(),

		Comment("add the module's own flags last, so one that clashes with a flag above is reported"),
		Var().Id("err").Error(),
		Id("moduleFlags").Op(",").Id("err").Op("=").Qual(libPath, "AddModuleFlags").Call(
			Id("installHooks"), Id("installCmd").Dot("Flags").Call(),
		),
		If(Id("err").Op("!=").Nil()).Block(
			Panic(Id("err")),
		),
	)
	f.Line()

	// write code to file if not excluded by SDK config
	genFilepath := installCmdFilepath(sdkConfig)
	switch {
	case util.IsExcluded(sdkConfig.ExcludeFiles, genFilepath):
		cli.Info(fmt.Sprintf("source code generation skipped for %s", genFilepath))

		// a module that maintains its own install_gen.go still clashes with an
		// install.go that defines installCmd. With no install_gen.go, install.go
		// is the module's only install command and there is nothing to report
		if _, err := os.Stat(genFilepath); err == nil {
			if err := reportScaffoldedInstallCmd(sdkConfig); err != nil {
				cli.Warning(err.Error())
			}
		}
	case slices.Contains(sdkConfig.ExcludeFiles, scaffoldedInstallCmdFilepath(sdkConfig)):
		// the module opted out of generating its install command before it was
		// boilerplate, so keep its own command and generate no second one
		cli.Info(legacyInstallCmdExclusionMessage(sdkConfig))

		// a check measures how far the module's own command is from the
		// generated one
		if util.CheckEnabled() {
			if err := util.CheckJenFile(f, scaffoldedInstallCmdFilepath(sdkConfig), false); err != nil {
				return err
			}
		}

		// an install_gen.go from before the exclusion still clashes with
		// install.go. Tell the developer, as the build fails on it otherwise with
		// no hint why
		if err := reportStaleGeneratedInstallCmd(sdkConfig); err != nil {
			cli.Warning(err.Error())
		}
	default:
		if _, err := util.WriteCodeToFile(f, genFilepath, true); err != nil {
			return fmt.Errorf("failed to write generated code to file %s: %w", genFilepath, err)
		}
		cli.Info(fmt.Sprintf("source code for plugin install command written to %s", genFilepath))

		// tell the developer about an install.go that now conflicts. Only when the
		// generated command was written: otherwise install.go is the module's only
		// install command and deleting it would remove that
		if err := reportScaffoldedInstallCmd(sdkConfig); err != nil {
			cli.Warning(err.Error())
		}

		// a check reports how far an outdated scaffold is from the command the
		// SDK generates now
		if util.CheckEnabled() {
			path, err := findScaffoldedInstallCmd(sdkConfig)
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
