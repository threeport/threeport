package installer

import (
	"fmt"
	"path/filepath"

	. "github.com/dave/jennifer/jen"
	"github.com/gertd/go-pluralize"
	"github.com/iancoleman/strcase"

	cli "github.com/threeport/threeport/pkg/cli/v0"
	sdk "github.com/threeport/threeport/pkg/sdk/v0"
	"github.com/threeport/threeport/pkg/sdk/v0/gen"
	"github.com/threeport/threeport/pkg/sdk/v0/util"
	installer "github.com/threeport/threeport/pkg/threeport-installer/v0"
)

// installerFilepath is where the module's installer is generated.
var installerFilepath = filepath.Join("pkg", "installer", "v0", "installer_gen.go")

// libPath is the Threeport installer library the generated installer calls.
const libPath = "github.com/threeport/threeport/pkg/threeport-installer/v0"

// GenInstaller generates the installer package for module projects that
// installs the module components alongside an existing Threeport control
// plane and registers that module with Threeport.
func GenInstaller(gen *gen.Generator, sdkConfig *sdk.SdkConfig) error {
	f := NewFile("v0")
	f.HeaderComment(sdk.HeaderCommentGenNoEdit)

	f.ImportAlias("k8s.io/apimachinery/pkg/apis/meta/v1", "metav1")
	f.ImportAlias("github.com/threeport/threeport/pkg/kube/v0", "kube")
	f.ImportAlias("github.com/threeport/threeport/pkg/api-server/v0/database", "tp_database")
	f.ImportAlias("github.com/threeport/threeport/pkg/api/v0", "tp_api")
	f.ImportAlias("github.com/threeport/threeport/pkg/client/v0", "tp_client")
	f.ImportAlias("github.com/threeport/threeport/pkg/client/lib/v0", "client_lib")
	f.ImportAlias("github.com/threeport/threeport/pkg/auth/v0", "tp_auth")
	f.ImportAlias("github.com/threeport/threeport/pkg/threeport-installer/v0", "tp_installer")
	f.ImportAlias("github.com/threeport/threeport/pkg/util/v0", "util")
	for _, objCollection := range gen.VersionedApiObjectCollections {
		f.ImportAlias(
			fmt.Sprintf("%s/pkg/api/%s", gen.ModulePath, objCollection.Version),
			fmt.Sprintf("api_%s", objCollection.Version),
		)
		f.ImportAlias(
			fmt.Sprintf("%s/pkg/client/%s", gen.ModulePath, objCollection.Version),
			fmt.Sprintf("client_%s", objCollection.Version),
		)
	}

	pluralizeClient := pluralize.NewClient()

	// the hooks the installer holds: the module's, or the no-op base
	var newHooks Code = Op("&").Qual(libPath, "ModuleInstallHooksBase").Values()
	if hooks := sdkConfig.Installer.Hooks; hooks != nil {
		newHooks = Qual(hooks.PackagePath, hooks.FuncName).Call()
	}

	moduleNameKebab := strcase.ToKebab(sdkConfig.ModuleName)
	moduleNameSnake := strcase.ToSnake(sdkConfig.ModuleName)
	moduleNameCamel := strcase.ToCamel(sdkConfig.ModuleName)
	moduleNameLowerCamel := strcase.ToLowerCamel(sdkConfig.ModuleName)

	// the name the module registers its API with
	moduleAPIName := fmt.Sprintf("%s/%s-module-api", sdkConfig.ApiNamespace, moduleNameKebab)

	// pick the first API object's collection path constant as the readiness probe
	// any collection GET is enough, so the first object found is used
	var readinessRouteVersion string
	var readinessRoutePathConst string
	for _, objCollection := range gen.VersionedApiObjectCollections {
		for _, objGroup := range objCollection.VersionedApiObjectGroups {
			for _, apiObject := range objGroup.ApiObjects {
				readinessRouteVersion = objCollection.Version
				readinessRoutePathConst = fmt.Sprintf(
					"Path%s",
					pluralizeClient.Pluralize(apiObject.TypeName, 2, false),
				)
				break
			}
			if readinessRoutePathConst != "" {
				break
			}
		}
		if readinessRoutePathConst != "" {
			break
		}
	}

	f.Const().Defs(
		Id("ReleaseImageNamespace").Op("=").Lit(sdkConfig.ImageNamespace),
		Id("DevImageNamespace").Op("=").Lit("localhost:5001"),
		Id("DbInitFilename").Op("=").Lit("db.sql"),
		Id("DbInitLocation").Op("=").Lit("/etc/threeport/db-create"),
		Id("ThreeportApiConfigSecret").Op("=").Lit(installer.ThreeportApiConfigSecret),
		Id("ModuleApiConfigSecret").Op("=").Lit("module-api-config"),
		Id("defaultNamespace").Op("=").Lit(fmt.Sprintf(
			"threeport-%s",
			moduleNameKebab,
		)),
		Id("defaultThreeportNamespace").Op("=").Lit("threeport-control-plane"),
		Id("apiServerName").Op("=").Lit(fmt.Sprintf(
			"threeport-%s-api-server",
			strcase.ToKebab(sdkConfig.ModuleName),
		)),
		Id("tpApiCaSecretName").Op("=").Lit("threeport-api-ca"),
		Id("tpApiCertSecretName").Op("=").Lit("threeport-api-client-cert"),
	)

	f.Comment("apiServerPodLabels returns the labels of the module API server's pods,")
	f.Comment("which the control plane's database admits.")
	f.Func().Id("apiServerPodLabels").Params().Map(String()).String().Block(
		Return(Map(String()).String().Values(Dict{
			Lit("app.kubernetes.io/name"): Id("apiServerName"),
		})),
	)
	f.Line()

	f.Comment("Installer contains the values needed for a module installation.")
	f.Type().Id("Installer").Struct(
		Comment("dynamice interface client for Kubernetes API"),
		Id("KubeClient").Qual("k8s.io/client-go/dynamic", "Interface"),

		Line().Comment("Kubernetes API REST mapper"),
		Id("KubeRestMapper").Op("*").Qual("k8s.io/apimachinery/pkg/api/meta", "RESTMapper"),

		Line().Comment("The Kubernetes namespace to install the module components in."),
		Id("ModuleNamespace").String(),

		Line().Comment("The Kubernetes namespace the Threeport control plane is installed in."),
		Id("ThreeportNamespace").String(),

		Line().Comment("HTTP client for calls to the Threeport API. The module API server is"),
		Comment("reached through the Threeport API, so this client is used to confirm the"),
		Comment("module API server is serving before the install returns."),
		Id("ApiClient").Op("*").Qual("net/http", "Client"),

		Line().Comment("The Threeport API endpoint. Module routes are served through this"),
		Comment("endpoint, so a module route is polled here to confirm readiness."),
		Id("ApiEndpoint").String(),

		Line().Comment("The container image repository to pull module's API server and"),
		Comment("controller/s' container images from."),
		Id("ControlPlaneImageRepo").String(),

		Line().Comment("The container image tag to use for module's API server and"),
		Comment("controller/s' container image."),
		Id("ControlPlaneImageTag").String(),

		Line().Comment("If true, auth is enabled on Threeport API."),
		Id("AuthEnabled").Bool(),

		Line().Comment("If true, pod imagePullPolicy is set to Always so each rollout"),
		Comment("re-pulls the tag. Use for development iteration where you push"),
		Comment("a moving tag like 'dev-amd64' and want the cluster to pick up"),
		Comment("the latest push without rotating tags."),
		Id("Debug").Bool(),

		Line().Comment("Path to a docker config JSON file. When set, the installer"),
		Comment("creates a dockerconfigjson Secret from it and references that"),
		Comment("Secret from each component's imagePullSecrets so the kubelet"),
		Comment("can pull images from a private registry."),
		Id("ImagePullSecretFile").String(),

		Line().Comment("The module's install hooks, called at fixed points of the install."),
		Comment("NewInstaller sets the module's hooks, or no-op hooks when the module"),
		Comment("has none."),
		Id("Hooks").Qual(libPath, "ModuleInstallHooks"),

		Line().Comment("The loaded Threeport config, a *cli.ThreeportConfig, given to hooks."),
		Id("ThreeportConfig").Any(),

		Line().Comment("The name of the control plane in the Threeport config that the"),
		Comment("install is connected to, given to hooks."),
		Id("ControlPlaneName").String(),

		Line().Comment("The Kubernetes runtime instance that hosts the control plane, given"),
		Comment("to hooks."),
		Id("KubernetesRuntimeInstance").Op("*").Qual(
			"github.com/threeport/threeport/pkg/api/v0",
			"KubernetesRuntimeInstance",
		),

		Line().Comment("The module's install config, which the install command fills from the"),
		Comment("module's defaults, the install config file and the module's flags.  Hooks"),
		Comment("get it, and the installer stores it after the install.  Nil when the"),
		Comment("module has no install config."),
		Id("InstallConfig").Any(),

		Line().Comment("If true, an uninstall leaves the module's tables in the control"),
		Comment("plane's database."),
		Id("KeepData").Bool(),
	)

	// emit getImagePullPolicy() helper on Installer so the per-deployment
	// codegen below can call i.getImagePullPolicy() rather than hardcode
	// a literal. Debug=true returns "Always", anything else "IfNotPresent".
	f.Comment("NewHooks returns the module's install hooks, or no-op hooks when the module")
	f.Comment("has none.  The install command registers the hooks' flags and fills their")
	f.Comment("install config, and the installer it builds must hold the same hooks, so the")
	f.Comment("command takes them from here and gives them to the installer.")
	f.Func().Id("NewHooks").Params().Qual(libPath, "ModuleInstallHooks").Block(
		Return(newHooks),
	)
	f.Line()

	f.Comment("getImagePullPolicy returns Always when Debug is true so a moving")
	f.Comment("dev tag is re-pulled on every pod restart, IfNotPresent otherwise.")
	f.Func().Params(Id("i").Op("*").Id("Installer")).Id("getImagePullPolicy").Params().String().Block(
		If(Id("i").Dot("Debug")).Block(
			Return().Lit("Always"),
		),
		Return().Lit("IfNotPresent"),
	)

	f.Comment(fmt.Sprintf(
		"NewInstaller returns a %s module installer with default values.",
		moduleNameKebab,
	))
	f.Func().Id("NewInstaller").Params(
		Line().Id("kubeClient").Qual("k8s.io/client-go/dynamic", "Interface"),
		Line().Id("restMapper").Op("*").Qual("k8s.io/apimachinery/pkg/api/meta", "RESTMapper"),
		Line(),
	).Op("*").Id("Installer").Block(
		Id("defaultInstaller").Op(":=").Id("Installer").Values(Dict{
			Id("KubeClient"):         Id("kubeClient"),
			Id("KubeRestMapper"):     Id("restMapper"),
			Id("ModuleNamespace"):    Id("defaultNamespace"),
			Id("ThreeportNamespace"): Id("defaultThreeportNamespace"),
			Id("Hooks"):              Id("NewHooks").Call(),
		}),
		Line(),

		Return(Op("&").Id("defaultInstaller")),
	)

	f.Comment("hookContext returns what the installer gives its hooks.")
	f.Func().Params(Id("i").Op("*").Id("Installer")).Id("hookContext").Params().Op("*").Qual(
		libPath, "ModuleInstallContext",
	).Block(
		Return(Op("&").Qual(libPath, "ModuleInstallContext").Values(Dict{
			Id("KubeClient"):                Id("i").Dot("KubeClient"),
			Id("KubeRestMapper"):            Id("i").Dot("KubeRestMapper"),
			Id("ApiClient"):                 Id("i").Dot("ApiClient"),
			Id("ApiEndpoint"):               Id("i").Dot("ApiEndpoint"),
			Id("ThreeportConfig"):           Id("i").Dot("ThreeportConfig"),
			Id("ControlPlaneName"):          Id("i").Dot("ControlPlaneName"),
			Id("ControlPlaneNamespace"):     Id("i").Dot("ThreeportNamespace"),
			Id("KubernetesRuntimeInstance"): Id("i").Dot("KubernetesRuntimeInstance"),
			Id("ModuleNamespace"):           Id("i").Dot("ModuleNamespace"),
			Id("AuthEnabled"):               Id("i").Dot("AuthEnabled"),
			Id("ImageNamespace"):            Id("i").Dot("ControlPlaneImageRepo"),
			Id("ImageTag"):                  Id("i").Dot("ControlPlaneImageTag"),
			Id("InstallConfig"):             Id("i").Dot("InstallConfig"),
		})),
	)
	f.Line()

	// componentHook emits the call that lets the module's hooks change a
	// component's manifest before the installer applies it
	componentHook := func(g *Group, name Code, manifest *Statement) {
		g.Comment("let the module's hooks change the manifest before it is applied")
		g.If(Err().Op(":=").Qual(libPath, "ApplyComponentHook").Call(
			Id("i").Dot("Hooks"),
			Id("hookCtx"),
			name,
			manifest,
		), Err().Op("!=").Nil()).Block(
			Return(Err()),
		)
		g.Line()
	}

	f.Comment("findThreeportNamespace sets ThreeportNamespace to the namespace of the control")
	f.Comment("plane the API client is connected to, unless the caller set another one.")
	f.Func().Params(Id("i").Op("*").Id("Installer")).Id("findThreeportNamespace").Params().Error().Block(
		If(
			Id("i").Dot("ThreeportNamespace").Op("!=").Id("defaultThreeportNamespace").
				Op("||").Id("i").Dot("ApiClient").Op("==").Nil().
				Op("||").Id("i").Dot("ApiEndpoint").Op("==").Lit(""),
		).Block(
			Return(Nil()),
		),
		List(Id("controlPlane"), Err()).Op(":=").Qual(
			"github.com/threeport/threeport/pkg/client/v0",
			"GetSelfControlPlaneInstance",
		).Call(Id("i").Dot("ApiClient"), Id("i").Dot("ApiEndpoint")),
		If(Err().Op("!=").Nil()).Block(
			Return(Qual("fmt", "Errorf").Call(
				Lit("failed to get the connected control plane: %w"),
				Err(),
			)),
		),
		If(
			Id("controlPlane").Dot("Namespace").Op("!=").Nil().
				Op("&&").Op("*").Id("controlPlane").Dot("Namespace").Op("!=").Lit(""),
		).Block(
			Id("i").Dot("ThreeportNamespace").Op("=").Op("*").Id("controlPlane").Dot("Namespace"),
		),
		Line(),
		Return(Nil()),
	)
	f.Line()

	installFuncName := fmt.Sprintf("Install%sModule", moduleNameCamel)
	f.Comment(fmt.Sprintf(
		"%s installs the controller and API for the %s module.",
		installFuncName,
		moduleNameKebab,
	))
	f.Func().Params(
		Id("i").Op("*").Id("Installer"),
	).Id(installFuncName).Params().Error().BlockFunc(func(g *Group) {
		g.Comment("install against the control plane the API client is connected to, so a")
		g.Comment("child control plane's own secrets are copied and not the default's")
		g.If(Err().Op(":=").Id("i").Dot("findThreeportNamespace").Call(), Err().Op("!=").Nil()).Block(
			Return(Err()),
		)
		g.Line()

		g.Comment("the context for the module's hooks, with the control plane namespace")
		g.Comment("the install resolved")
		g.Id("hookCtx").Op(":=").Id("i").Dot("hookContext").Call()
		g.Line()

		g.Comment("validate the install config before anything in the cluster changes.  What")
		g.Comment("ran above only reads from it")
		g.If(Err().Op(":=").Id("i").Dot("Hooks").Dot("Validate").Call(Id("hookCtx")), Err().Op("!=").Nil()).Block(
			Return(Qual("fmt", "Errorf").Call(
				Lit("invalid install config: %w"),
				Err(),
			)),
		)
		g.Line()

		g.Comment("refuse a module whose uninstall hasn't finished, which would remove what")
		g.Comment("this install creates")
		g.If(Err().Op(":=").Qual(libPath, "RejectUninstallingModule").Call(
			Line().Id("i").Dot("KubeClient"),
			Line().Id("i").Dot("ApiClient"),
			Line().Id("i").Dot("ApiEndpoint"),
			Line().Id("i").Dot("ThreeportNamespace"),
			Line().Lit(moduleNameKebab),
			Line().Lit(moduleAPIName),
			Line(),
		), Err().Op("!=").Nil()).Block(
			Return(Err()),
		)
		g.Line()

		g.Comment("refuse a namespace another control plane owns")
		g.If(Err().Op(":=").Qual(
			"github.com/threeport/threeport/pkg/threeport-installer/v0",
			"RejectExistingModuleNamespace",
		).Call(
			Line().Id("i.KubeClient"),
			Line().Id("i").Dot("ModuleNamespace"),
			Line().Id("i").Dot("ThreeportNamespace"),
			Line().Id("apiServerName"),
			Line(),
		).Op(";").Err().Op("!=").Nil()).Block(
			Return(Err()),
		)
		g.Line()

		g.Comment("create namespace")
		g.Var().Id("namespace").Op("=").Op("&").Qual(
			"k8s.io/apimachinery/pkg/apis/meta/v1/unstructured",
			"Unstructured",
		).Values(Dict{
			Line().Id("Object"): Map(String()).Interface().Values(Dict{
				Lit("apiVersion"): Lit("v1"),
				Lit("kind"):       Lit("Namespace"),
				Lit("metadata"): Map(String()).Interface().Values(Dict{
					Lit("name"): Id("i.ModuleNamespace"),
					Lit("labels"): Map(String()).Interface().Values(Dict{
						Qual(
							"github.com/threeport/threeport/pkg/threeport-installer/v0",
							"ModuleNamespaceOwnerLabel",
						): Id("i").Dot("ThreeportNamespace"),
					}),
				}),
			}).Op(",").Line(),
		})
		g.Line()

		g.If(List(Id("_"), Err()).Op(":=").Qual(
			"github.com/threeport/threeport/pkg/kube/v0",
			"CreateOrUpdateResource",
		).Call(
			Line().Id("namespace"),
			Line().Id("i.KubeClient"),
			Line().Op("*").Id("i.KubeRestMapper"),
			Line(),
		), Err().Op("!=").Nil()).Block(
			Return(Qual("fmt", "Errorf").Call(
				Lit(fmt.Sprintf(
					"failed to create/update %s module namespace: %%w",
					moduleNameKebab,
				)),
				Err(),
			)),
		)
		g.Line()

		g.Comment("run the module's pre-install hook, now the module namespace exists")
		g.If(Err().Op(":=").Id("i").Dot("Hooks").Dot("PreInstall").Call(Id("hookCtx")), Err().Op("!=").Nil()).Block(
			Return(Qual("fmt", "Errorf").Call(
				Lit("pre-install hook failed: %w"),
				Err(),
			)),
		)
		g.Line()

		g.Comment("admit this module's API server, from this namespace only, to the")
		g.Comment("control plane's database: its db-init and database-migrator init")
		g.Comment("containers and the API server itself connect to it directly")
		g.If(Err().Op(":=").Qual(
			"github.com/threeport/threeport/pkg/threeport-installer/v0",
			"InstallModuleDatabasePolicy",
		).Call(
			Line().Id("i.KubeClient"),
			Line().Op("*").Id("i.KubeRestMapper"),
			Line().Id("i").Dot("ThreeportNamespace"),
			Line().Id("i").Dot("ModuleNamespace"),
			Line().Id("apiServerName"),
			Line().Id("apiServerPodLabels").Call(),
			Line(),
		).Op(";").Err().Op("!=").Nil()).Block(
			Return(Qual("fmt", "Errorf").Call(
				Lit("failed to install the module's database network policy: %w"),
				Err(),
			)),
		)
		g.Line()

		g.Comment("copy secrets into module namespace")
		for _, secretName := range installer.ModuleCopiedSecretNames() {
			g.If(Err().Op(":=").Qual(
				"github.com/threeport/threeport/pkg/threeport-installer/v0",
				"CopySecret",
			).Call(
				Line().Id("i.KubeClient"),
				Line().Op("*").Id("i.KubeRestMapper"),
				Line().Lit(secretName),
				Line().Id("i").Dot("ThreeportNamespace"),
				Line().Id("i").Dot("ModuleNamespace"),
				Line(),
			).Op(";").Err().Op("!=").Nil()).Block(
				Return(Qual("fmt", "Errorf").Call(
					Lit("failed to copy secret: %w"),
					Err(),
				)),
			)
			g.Line()
		}
		g.Line()

		g.Comment("add secret for module API config")
		g.Id("moduleApiSecret").Op(":=").Qual(
			"github.com/threeport/threeport/pkg/threeport-installer/v0",
			"ModuleApiConfigSecret",
		).Call(
			Id("i.ModuleNamespace"),
			Id("apiServerName"),
			Id("i.AuthEnabled"),
		)
		g.If(List(Id("_"), Err()).Op(":=").Qual(
			"github.com/threeport/threeport/pkg/kube/v0",
			"CreateOrUpdateResource",
		).Call(
			Id("moduleApiSecret"),
			Id("i.KubeClient"),
			Op("*").Id("i.KubeRestMapper"),
		), Err().Op("!=").Nil()).Block(
			Return(Qual("fmt", "Errorf").Call(
				Lit("failed to create/update module API config secret: %w"),
				Err(),
			)),
		)
		g.Line()

		g.Comment("optional image pull secret: when a docker config file is given,")
		g.Comment("create a dockerconfigjson Secret from it and reference it from")
		g.Comment("each component below so the kubelet can pull private images")
		g.Var().Id("imagePullSecrets").Op("=").Index().Interface().Values()
		g.If(Id("i").Dot("ImagePullSecretFile").Op("!=").Lit("")).BlockFunc(func(g *Group) {
			g.List(Id("dockerConfig"), Err()).Op(":=").Qual("os", "ReadFile").Call(
				Id("i").Dot("ImagePullSecretFile"),
			)
			g.If(Err().Op("!=").Nil()).Block(
				Return(Qual("fmt", "Errorf").Call(
					Lit("failed to read image pull secret file: %w"),
					Err(),
				)),
			)
			g.Var().Id("imagePullSecret").Op("=").Op("&").Qual(
				"k8s.io/apimachinery/pkg/apis/meta/v1/unstructured",
				"Unstructured",
			).Values(Dict{
				Line().Id("Object"): Map(String()).Interface().Values(Dict{
					Lit("apiVersion"): Lit("v1"),
					Lit("kind"):       Lit("Secret"),
					Lit("type"):       Lit("kubernetes.io/dockerconfigjson"),
					Lit("metadata"): Map(String()).Interface().Values(Dict{
						Lit("name"): Lit(fmt.Sprintf(
							"threeport-%s-image-pull-secret",
							moduleNameKebab,
						)),
						Lit("namespace"): Id("i.ModuleNamespace"),
					}),
					Lit("stringData"): Map(String()).Interface().Values(Dict{
						Line().Lit(".dockerconfigjson"): String().Call(Id("dockerConfig")).Op(",").Line(),
					}),
				}).Op(",").Line(),
			})
			g.If(List(Id("_"), Err()).Op(":=").Qual(
				"github.com/threeport/threeport/pkg/kube/v0",
				"CreateOrUpdateResource",
			).Call(
				Id("imagePullSecret"),
				Id("i.KubeClient"),
				Op("*").Id("i.KubeRestMapper"),
			), Err().Op("!=").Nil()).Block(
				Return(Qual("fmt", "Errorf").Call(
					Lit("failed to create/update image pull secret: %w"),
					Err(),
				)),
			)
			g.Id("imagePullSecrets").Op("=").Index().Interface().Values(
				Line().Map(String()).Interface().Values(Dict{
					Line().Lit("name"): Lit(fmt.Sprintf(
						"threeport-%s-image-pull-secret",
						moduleNameKebab,
					)).Op(",").Line(),
				}).Op(",").Line(),
			)
		})
		g.Line()

		moduleDbName := fmt.Sprintf("threeport_%s_api", moduleNameSnake)
		g.Comment("create configmap used to initialize API database")
		g.Var().Id("dbCreateConfig").Op("=").Op("&").Qual(
			"k8s.io/apimachinery/pkg/apis/meta/v1/unstructured",
			"Unstructured",
		).Values(Dict{
			Id("Object"): Map(String()).Interface().Values(Dict{
				Lit("apiVersion"): Lit("v1"),
				Lit("kind"):       Lit("ConfigMap"),
				Lit("metadata"): Map(String()).Interface().Values(Dict{
					Lit("name"):      Lit("db-create"),
					Lit("namespace"): Id("i.ModuleNamespace"),
				}),
				Lit("data"): Map(String()).Interface().Values(Dict{
					Line().Lit("db.sql"): Lit(fmt.Sprintf(`CREATE USER IF NOT EXISTS threeport;
CREATE DATABASE IF NOT EXISTS %[1]s encoding='utf-8';
GRANT ALL ON DATABASE %[1]s TO threeport;`, moduleDbName)).Op(",").Line(),
				}),
			}),
		})
		g.Line()

		g.If(List(Id("_"), Err()).Op(":=").Qual(
			"github.com/threeport/threeport/pkg/kube/v0",
			"CreateOrUpdateResource",
		).Call(
			Id("dbCreateConfig"),
			Id("i.KubeClient"),
			Op("*").Id("i.KubeRestMapper"),
		), Err().Op("!=").Nil()).Block(
			Return(Qual("fmt", "Errorf").Call(
				Lit(fmt.Sprintf(
					"failed to create/update %s DB initialization configmap: %%w",
					moduleNameKebab,
				)),
				Err(),
			)),
		)
		g.Line()

		g.Comment("establish volumes and volume mounts for the Threeport API server creds as needed")
		g.Id("tpAuthVolumes").Op(":=").Index().Interface().Values()
		g.Id("tpAuthVolumeMounts").Op(":=").Index().Interface().Values()
		g.If(Id("i").Dot("AuthEnabled")).Block(
			Comment("if auth is enabled, get the Threeport API server CA cert and key from"),
			Comment("the Kubernetes cluster."),
			List(Id("caCert"), Id("caKey"), Err()).Op(":=").Id("i").Dot("getApiCa").Call(),
			If(Err().Op("!=").Nil()).Block(
				Return(Qual("fmt", "Errorf").Call(Lit("failed to retrieve Threeport API CA cert and key: %w"), Err())),
			),
			Line(),
			Comment("load the cert and key"),
			List(Id("x509CaCert"), Id("rsaCaKey"), Err()).Op(":=").Id("loadApiCa").Call(Id("caCert"), Id("caKey")),
			If(Err().Op("!=").Nil()).Block(
				Return(Qual("fmt", "Errorf").Call(Lit("failed to load Threeport API CA cert and key: %w"), Err())),
			),
			Line(),
			Comment("build the module API server service fqdn so the cert covers the name"),
			Comment("the core uses when it proxies requests to this module over https"),
			Id("moduleApiServiceName").Op(":=").Qual("fmt", "Sprintf").Call(
				Lit("%s.%s.svc.cluster.local"),
				Id("apiServerName"),
				Id("i.ModuleNamespace"),
			),
			Line(),
			Comment("generate a cert and key for the controller that connects to the"),
			Comment("Threeport API and for the module API server that serves https; the cert"),
			Comment("subject carries the control plane organizational unit and the alt name"),
			Comment("covers the module API server service fqdn"),
			List(Id("clientCert"), Id("clientKey"), Err()).Op(":=").Qual(
				"github.com/threeport/threeport/pkg/auth/v0",
				"GenerateCertificate",
			).Call(
				Id("x509CaCert"),
				Id("rsaCaKey"),
				Lit(fmt.Sprintf("%s-threeport-module", moduleNameKebab)),
				Lit(sdkConfig.ApiNamespace),
				Qual("github.com/threeport/threeport/pkg/auth/v0", "OUControlPlane"),
				Id("moduleApiServiceName"),
			),
			If(Err().Op("!=").Nil()).Block(
				Return(Qual("fmt", "Errorf").Call(Lit(fmt.Sprintf(
					"failed to generate client cert and key for %s controller: %%w",
					moduleNameKebab,
				)), Err())),
			),
			Line(),
			Comment("create secrets for controller to load credentials from"),
			If(Err().Op(":=").Id("i").Dot("createAuthCertSecrets").Call(
				Id("string").Call(Id("caCert")),
				Id("clientCert"),
				Id("clientKey"),
			), Err().Op("!=").Nil()).Block(
				Return(Qual("fmt", "Errorf").Call(Lit(fmt.Sprintf(
					"failed to create client auth certs for %s controller: %%w",
					moduleNameKebab,
				)), Err())),
			),
			Line(),
			Comment("add the volumes and volume mounts for deployment manifest"),
			Id("tpAuthVolumes").Op("=").Id("getTpAuthVolumes").Call(),
			Id("tpAuthVolumeMounts").Op("=").Id("getTpAuthVolumeMounts").Call(),
		)
		g.Line()

		g.Comment("mount the broker CA under the volume name the controller reconcile checks")
		g.Id("tpAuthVolumes").Op("=").Append(
			Id("tpAuthVolumes"),
			Qual("github.com/threeport/threeport/pkg/threeport-installer/v0", "ModuleBrokerCAVolume").Call(),
		)
		g.Id("tpAuthVolumeMounts").Op("=").Append(
			Id("tpAuthVolumeMounts"),
			Qual("github.com/threeport/threeport/pkg/threeport-installer/v0", "ModuleBrokerCAVolumeMount").Call(),
		)
		g.Id("tpAuthVolumeMounts").Op("=").Append(
			Id("tpAuthVolumeMounts"),
			Qual("github.com/threeport/threeport/pkg/threeport-installer/v0", "ModuleBrokerCASystemVolumeMount").Call(),
		)
		g.Line()

		g.Comment(fmt.Sprintf(
			"install %s API server deployment",
			moduleNameKebab,
		))
		g.Id("apiArgs").Op(":=").Index().Interface().Values(Lit("-auto-migrate=true"))
		g.If(Op("!").Id("i").Dot("AuthEnabled")).Block(
			Id("apiArgs").Op("=").Append(Id("apiArgs"), Lit("-auth-enabled=false")),
		)
		g.Id("apiVolumes").Op(":=").Id("tpAuthVolumes")
		g.Id("apiVolumes").Op("=").Append(Id("apiVolumes"), Map(String()).Interface().Values(Dict{
			Lit("name"): Lit("db-root-cert"),
			Lit("secret"): Map(String()).Interface().Values(Dict{
				Lit("defaultMode"): Lit(420),
				Lit("secretName"):  Lit("db-root-cert"),
			}),
		}))
		g.Id("apiVolumes").Op("=").Append(Id("apiVolumes"), Map(String()).Interface().Values(Dict{
			Lit("name"): Lit("db-threeport-cert"),
			Lit("secret"): Map(String()).Interface().Values(Dict{
				Lit("defaultMode"): Lit(420),
				Lit("secretName"):  Lit("db-threeport-cert"),
			}),
		}))
		g.Id("apiVolumes").Op("=").Append(Id("apiVolumes"), Map(String()).Interface().Values(Dict{
			Lit("name"): Id("ThreeportApiConfigSecret"),
			Lit("secret"): Map(String()).Interface().Values(Dict{
				Lit("defaultMode"): Lit(420),
				Lit("secretName"):  Id("ThreeportApiConfigSecret"),
			}),
		}))
		g.Id("apiVolumes").Op("=").Append(Id("apiVolumes"), Map(String()).Interface().Values(Dict{
			Lit("name"): Id("ModuleApiConfigSecret"),
			Lit("secret"): Map(String()).Interface().Values(Dict{
				Lit("defaultMode"): Lit(420),
				Lit("secretName"):  Id("ModuleApiConfigSecret"),
			}),
		}))
		g.Id("apiVolumes").Op("=").Append(Id("apiVolumes"), Map(String()).Interface().Values(Dict{
			Lit("configMap"): Map(String()).Interface().Values(Dict{
				Lit("defaultMode"): Lit(420),
				Lit("name"):        Lit("db-create"),
			}),
			Lit("name"): Lit("db-create"),
		}))
		g.Id("apiVolumeMounts").Op(":=").Id("tpAuthVolumeMounts")
		g.Id("apiVolumeMounts").Op("=").Append(Id("apiVolumeMounts"), Map(String()).Interface().Values(Dict{
			Lit("mountPath"): Lit("/etc/threeport/"),
			Lit("name"):      Id("ThreeportApiConfigSecret"),
		}))
		g.Id("apiVolumeMounts").Op("=").Append(Id("apiVolumeMounts"), Map(String()).Interface().Values(Dict{
			Lit("mountPath"): Lit("/etc/threeport/mod/"),
			Lit("name"):      Id("ModuleApiConfigSecret"),
		}))
		g.Id("apiVolumeMounts").Op("=").Append(Id("apiVolumeMounts"), Map(String()).Interface().Values(Dict{
			Lit("mountPath"): Lit("/etc/threeport/db-certs"),
			Lit("name"):      Lit("db-threeport-cert"),
		}))
		g.Comment("read the control plane tier")
		g.List(Id("controlPlaneNamespace"), Err()).Op(":=").Qual("github.com/threeport/threeport/pkg/kube/v0", "GetResource").Call(
			Lit(""),
			Lit("v1"),
			Lit("Namespace"),
			Lit(""),
			Id("i").Dot("ThreeportNamespace"),
			Id("i").Dot("KubeClient"),
			Op("*").Id("i").Dot("KubeRestMapper"),
		)
		g.If(Err().Op("!=").Nil()).Block(
			Return(Qual("fmt", "Errorf").Call(
				Lit("failed to read control plane namespace %s: %w"),
				Id("i").Dot("ThreeportNamespace"),
				Err(),
			)),
		)
		g.Id("replicas").Op(":=").Qual("github.com/threeport/threeport/pkg/threeport-installer/v0", "ComponentReplicas").Call(
			Id("controlPlaneNamespace").Dot("GetLabels").Call().Index(
				Qual("github.com/threeport/threeport/pkg/threeport-installer/v0", "LabelTier"),
			),
		)
		g.Line()
		g.Var().Id(fmt.Sprintf(
			"%sApiDeploy",
			moduleNameLowerCamel,
		)).Op("=").Op("&").Qual(
			"k8s.io/apimachinery/pkg/apis/meta/v1/unstructured",
			"Unstructured",
		).Values(Dict{
			Line().Id("Object"): Map(String()).Interface().Values(Dict{
				Lit("apiVersion"): Lit("apps/v1"),
				Lit("kind"):       Lit("Deployment"),
				Lit("metadata"): Map(String()).Interface().Values(Dict{
					Lit("name"):      Id("apiServerName"),
					Lit("namespace"): Id("i.ModuleNamespace"),
				}),
				Lit("spec"): Map(String()).Interface().Values(Dict{
					Lit("replicas"): Id("replicas"),
					Lit("selector"): Map(String()).Interface().Values(Dict{
						Line().Lit("matchLabels"): Map(String()).Interface().Values(Dict{
							Line().Lit("app.kubernetes.io/name"): Id("apiServerName").Op(",").Line(),
						}).Op(",").Line(),
					}),
					Lit("strategy"): Map(String()).Interface().Values(Dict{
						Lit("rollingUpdate"): Map(String()).Interface().Values(Dict{
							Lit("maxSurge"):       Lit("25%"),
							Lit("maxUnavailable"): Lit("25%"),
						}),
						Lit("type"): Lit("RollingUpdate"),
					}),
					Lit("template"): Map(String()).Interface().Values(Dict{
						Lit("metadata"): Map(String()).Interface().Values(Dict{
							Lit("creationTimestamp"): Nil(),
							Lit("labels"): Map(String()).Interface().Values(Dict{
								Line().Lit("app.kubernetes.io/name"): Id("apiServerName").Op(",").Line(),
							}),
						}),
						Lit("spec"): Map(String()).Interface().Values(Dict{
							Lit("affinity"): Qual(
								"github.com/threeport/threeport/pkg/threeport-installer/v0",
								"ComponentAntiAffinity",
							).Call(Id("apiServerName")),
							Lit("containers"): Index().Interface().Values(
								Line().Map(String()).Interface().Values(Dict{
									Lit("args"): Id("apiArgs"),
									Lit("command"): Index().Interface().Values(
										Line().Lit("/rest-api"),
										Line(),
									),
									Lit("env"): Index().Interface().Values(
										Line().Map(String()).Interface().Values(Dict{
											Line().Lit("name"):  Lit("MODULE_IMAGE_NAMESPACE"),
											Line().Lit("value"): Id("i").Dot("ControlPlaneImageRepo"),
										}),
										Line().Map(String()).Interface().Values(Dict{
											Line().Lit("name"):  Lit("MODULE_IMAGE_TAG"),
											Line().Lit("value"): Id("i").Dot("ControlPlaneImageTag"),
										}).Op(",").Line(),
									),
									Lit("envFrom"): Index().Interface().Values(
										Line().Map(String()).Interface().Values(Dict{
											Line().Lit("secretRef"): Map(String()).Interface().Values(Dict{
												Line().Lit("name"): Lit("encryption-key").Op(",").Line(),
											}).Op(",").Line(),
										}).Op(",").Line(),
									),
									Lit("image"): Qual("fmt", "Sprintf").Call(
										Line().Lit(fmt.Sprintf(
											"%%s/threeport-%s-rest-api:%%s",
											moduleNameKebab,
										)),
										Line().Id("i").Dot("ControlPlaneImageRepo"),
										Line().Id("i").Dot("ControlPlaneImageTag"),
										Line(),
									),
									Lit("imagePullPolicy"): Id("i").Dot("getImagePullPolicy").Call(),
									Lit("name"):            Lit("api-server"),
									Lit("ports"): Index().Interface().Values(
										Line().Map(String()).Interface().Values(Dict{
											Lit("containerPort"): Lit(1323),
											Lit("name"):          Lit("api"),
											Lit("protocol"):      Lit("TCP"),
										}).Op(",").Line(),
									),
									Lit("readinessProbe"): Map(String()).Interface().Values(Dict{
										Lit("failureThreshold"): Lit(1),
										Lit("httpGet"): Map(String()).Interface().Values(Dict{
											Lit("path"):   Lit("/readyz"),
											Lit("port"):   Lit(8081),
											Lit("scheme"): Lit("HTTP"),
										}),
										Lit("initialDelaySeconds"): Lit(1),
										Lit("periodSeconds"):       Lit(2),
										Lit("successThreshold"):    Lit(1),
										Lit("timeoutSeconds"):      Lit(1),
									}),
									Lit("volumeMounts"): Id("apiVolumeMounts"),
								}).Op(",").Line(),
							),
							Lit("initContainers"): Index().Interface().Values(
								Line().Map(String()).Interface().Values(Dict{
									Lit("command"): Index().Interface().Values(
										Line().Lit("bash"),
										Line().Lit("-c"),
										Line().Qual("fmt", "Sprintf").Call(
											Lit("cockroach sql --certs-dir=/etc/threeport/db-certs --host crdb.%s.svc.cluster.local --port 26257 -f /etc/threeport/db-create/db.sql"),
											Id("i").Dot("ThreeportNamespace"),
										).Op(",").Line()),
									Lit("image"): Qual("fmt", "Sprintf").Call(
										Lit("docker.io/cockroachdb/cockroach:%s"),
										Qual("github.com/threeport/threeport/pkg/threeport-installer/v0", "DatabaseImageTag"),
									),
									Lit("imagePullPolicy"): Id("i").Dot("getImagePullPolicy").Call(),
									Lit("name"):            Lit("db-init"),
									Lit("volumeMounts"): Index().Interface().Values(
										Line().Map(String()).Interface().Values(Dict{
											Lit("mountPath"): Lit("/etc/threeport/db-create"),
											Lit("name"):      Lit("db-create"),
										}),
										Line().Map(String()).Interface().Values(Dict{
											Lit("mountPath"): Lit("/etc/threeport/db-certs"),
											Lit("name"):      Lit("db-root-cert"),
										}).Op(",").Line(),
									),
								}),
								Line().Map(String()).Interface().Values(Dict{
									Lit("args"): Index().Interface().Values(
										Line().Lit("-env-file=/etc/threeport/env"),
										Line().Lit("up"),
										Line(),
									),
									Lit("command"): Index().Interface().Values(
										Line().Lit("/database-migrator"),
										Line(),
									),
									Lit("image"): Qual("fmt", "Sprintf").Call(
										Line().Lit(fmt.Sprintf(
											"%%s/threeport-%s-database-migrator:%%s",
											moduleNameKebab,
										)),
										Line().Id("i").Dot("ControlPlaneImageRepo"),
										Line().Id("i").Dot("ControlPlaneImageTag"),
										Line(),
									),
									Lit("imagePullPolicy"): Id("i").Dot("getImagePullPolicy").Call(),
									Lit("name"):            Lit("database-migrator"),
									Lit("volumeMounts"): Index().Interface().Values(
										Line().Map(String()).Interface().Values(Dict{
											Lit("mountPath"): Lit("/etc/threeport/"),
											Lit("name"):      Id("ThreeportApiConfigSecret"),
										}),
										Line().Map(String()).Interface().Values(Dict{
											Lit("mountPath"): Lit("/etc/threeport/db-certs"),
											Lit("name"):      Lit("db-threeport-cert"),
										}).Op(",").Line(),
									),
								}).Op(",").Line(),
							),
							Lit("restartPolicy"):                 Lit("Always"),
							Lit("terminationGracePeriodSeconds"): Lit(30),
							Lit("volumes"):                       Id("apiVolumes"),
							Lit("imagePullSecrets"):              Id("imagePullSecrets"),
						}),
					}),
				}),
			}).Op(",").Line(),
		})
		g.Line()

		componentHook(g, Id("apiServerName"), Id(fmt.Sprintf("%sApiDeploy", moduleNameLowerCamel)))
		g.If(List(Id("_"), Err()).Op(":=").Qual(
			"github.com/threeport/threeport/pkg/kube/v0",
			"CreateOrUpdateResource",
		).Call(
			Id(fmt.Sprintf(
				"%sApiDeploy",
				moduleNameLowerCamel,
			)),
			Id("i.KubeClient"),
			Op("*").Id("i.KubeRestMapper"),
		), Err().Op("!=").Nil()).Block(
			Return(Qual("fmt", "Errorf").Call(
				Lit(fmt.Sprintf(
					"failed to create/update %s API deployment: %%w",
					moduleNameKebab,
				)),
				Err(),
			)),
		)
		g.Line()

		g.Comment("keep one API server pod through a voluntary disruption")
		g.If(Err().Op(":=").Qual(
			"github.com/threeport/threeport/pkg/threeport-installer/v0",
			"ApplyComponentDisruptionBudget",
		).Call(
			Id("i").Dot("KubeClient"),
			Id("i").Dot("KubeRestMapper"),
			Id("i").Dot("ModuleNamespace"),
			Id("apiServerName"),
			Id("replicas"),
		), Err().Op("!=").Nil()).Block(
			Return(Qual("fmt", "Errorf").Call(
				Lit(fmt.Sprintf(
					"failed to apply %s API pod disruption budget: %%w",
					moduleNameKebab,
				)),
				Err(),
			)),
		)
		g.Line()

		g.Comment(fmt.Sprintf(
			"install %s API server service",
			moduleNameKebab,
		))
		g.Comment("serve mtls over https when auth is enabled, plain http otherwise")
		g.Id("apiServicePortName").Op(":=").Lit("http")
		g.Id("apiServicePort").Op(":=").Lit(80)
		g.If(Id("i").Dot("AuthEnabled")).Block(
			Id("apiServicePortName").Op("=").Lit("https"),
			Id("apiServicePort").Op("=").Lit(443),
		)
		g.Var().Id(fmt.Sprintf(
			"%sApiService",
			moduleNameLowerCamel,
		)).Op("=").Op("&").Qual(
			"k8s.io/apimachinery/pkg/apis/meta/v1/unstructured",
			"Unstructured",
		).Values(Dict{
			Line().Id("Object"): Map(String()).Interface().Values(Dict{
				Lit("apiVersion"): Lit("v1"),
				Lit("kind"):       Lit("Service"),
				Lit("metadata"): Map(String()).Interface().Values(Dict{
					Lit("labels"): Map(String()).Interface().Values(Dict{
						Line().Lit("app.kubernetes.io/name"): Id("apiServerName").Op(",").Line(),
					}),
					Lit("name"):      Id("apiServerName"),
					Lit("namespace"): Id("i").Dot("ModuleNamespace"),
				}),
				Lit("spec"): Map(String()).Interface().Values(Dict{
					Lit("ports"): Index().Interface().Values(
						Line().Map(String()).Interface().Values(Dict{
							Lit("name"):       Id("apiServicePortName"),
							Lit("port"):       Id("apiServicePort"),
							Lit("protocol"):   Lit("TCP"),
							Lit("targetPort"): Lit(1323),
						}).Op(",").Line(),
					),
					Lit("selector"): Map(String()).Interface().Values(Dict{
						Line().Lit("app.kubernetes.io/name"): Id("apiServerName").Op(",").Line(),
					}),
				}),
			}).Op(",").Line(),
		})
		componentHook(g, Id("apiServerName"), Id(fmt.Sprintf("%sApiService", moduleNameLowerCamel)))
		g.If(
			List(Id("_"), Err()).Op(":=").Id("kube").Dot("CreateOrUpdateResource").Call(
				Id(fmt.Sprintf(
					"%sApiService",
					moduleNameLowerCamel,
				)),
				Id("i").Dot("KubeClient"),
				Op("*").Id("i").Dot("KubeRestMapper"),
			),
			Err().Op("!=").Nil(),
		).Block(
			Return(Qual("fmt", "Errorf").Call(Lit(fmt.Sprintf(
				"failed to create/updated %s API service: %%w",
				moduleNameKebab,
			)), Err())),
		)
		g.Line()

		g.Comment(fmt.Sprintf(
			"install %s controller/s",
			moduleNameKebab,
		))
		g.Comment("set auth enabled flag if auth not enabled (default is true)")
		g.Id("controllerArgs").Op(":=").Index().Interface().Values()
		g.If(Op("!").Id("i").Dot("AuthEnabled")).Block(
			Id("controllerArgs").Op("=").Append(Id("controllerArgs"), Lit("-auth-enabled=false")),
		)
		g.Line()
		for _, objGroup := range gen.ApiObjectGroups {
			// skip if no controllers for this object group
			if len(objGroup.ReconciledObjects) == 0 {
				continue
			}
			g.Var().Id(fmt.Sprintf(
				"%sControllerDeploy",
				strcase.ToCamel(objGroup.ControllerShortName),
			)).Op("=").Op("&").Qual(
				"k8s.io/apimachinery/pkg/apis/meta/v1/unstructured",
				"Unstructured",
			).Values(Dict{
				Line().Id("Object"): Map(String()).Interface().Values(Dict{
					Lit("apiVersion"): Lit("apps/v1"),
					Lit("kind"):       Lit("Deployment"),
					Lit("metadata"): Map(String()).Interface().Values(Dict{
						Lit("name"): Lit(fmt.Sprintf(
							"threeport-%s-%s-controller",
							moduleNameKebab,
							objGroup.ControllerShortName,
						)),
						Lit("namespace"): Id("i.ModuleNamespace"),
					}),
					Lit("spec"): Map(String()).Interface().Values(Dict{
						Lit("replicas"): Id("replicas"),
						Lit("selector"): Map(String()).Interface().Values(Dict{
							Line().Lit("matchLabels"): Map(String()).Interface().Values(Dict{
								Line().Lit("app.kubernetes.io/name"): Lit(fmt.Sprintf(
									"threeport-%s-%s-controller",
									moduleNameKebab,
									objGroup.ControllerShortName,
								)).Op(",").Line(),
							}).Op(",").Line(),
						}),
						Lit("strategy"): Map(String()).Interface().Values(Dict{
							Lit("rollingUpdate"): Map(String()).Interface().Values(Dict{
								Lit("maxSurge"):       Lit("25%"),
								Lit("maxUnavailable"): Lit("25%"),
							}),
							Lit("type"): Lit("RollingUpdate"),
						}),
						Lit("template"): Map(String()).Interface().Values(Dict{
							Lit("metadata"): Map(String()).Interface().Values(Dict{
								Line().Lit("labels"): Map(String()).Interface().Values(Dict{
									Line().Lit("app.kubernetes.io/name"): Lit(fmt.Sprintf(
										"threeport-%s-%s-controller",
										moduleNameKebab,
										objGroup.ControllerShortName,
									)).Op(",").Line(),
								}).Op(",").Line(),
							}),
							Lit("spec"): Map(String()).Interface().Values(Dict{
								Lit("affinity"): Qual(
									"github.com/threeport/threeport/pkg/threeport-installer/v0",
									"ComponentAntiAffinity",
								).Call(Lit(fmt.Sprintf(
									"threeport-%s-%s-controller",
									moduleNameKebab,
									objGroup.ControllerShortName,
								))),
								Lit("containers"): Index().Interface().Values(
									Line().Map(String()).Interface().Values(Dict{
										Lit("args"): Id("controllerArgs"),
										Lit("command"): Index().Interface().Values(
											Line().Lit(fmt.Sprintf(
												"/%s-controller",
												objGroup.ControllerShortName,
											)),
											Line(),
										),
										Lit("envFrom"): Index().Interface().Values(
											Line().Map(String()).Interface().Values(Dict{
												Line().Lit("secretRef"): Map(String()).Interface().Values(Dict{
													Line().Lit("name"): Lit("controller-config").Op(",").Line(),
												}).Op(",").Line(),
											}),
											Line().Map(String()).Interface().Values(Dict{
												Line().Lit("secretRef"): Map(String()).Interface().Values(Dict{
													Line().Lit("name"): Lit("encryption-key").Op(",").Line(),
												}).Op(",").Line(),
											}).Op(",").Line(),
										),
										Lit("image"): Qual("fmt", "Sprintf").Call(
											Line().Lit(fmt.Sprintf(
												"%%s/threeport-%s-%s-controller:%%s",
												moduleNameKebab,
												objGroup.ControllerShortName,
											)),
											Line().Id("i").Dot("ControlPlaneImageRepo"),
											Line().Id("i").Dot("ControlPlaneImageTag"),
											Line(),
										),
										Lit("imagePullPolicy"): Id("i").Dot("getImagePullPolicy").Call(),
										Lit("name"): Lit(fmt.Sprintf(
											"%s-%s-controller",
											moduleNameKebab,
											objGroup.ControllerShortName,
										)),
										Lit("volumeMounts"): Id("tpAuthVolumeMounts"),
										Lit("readinessProbe"): Map(String()).Interface().Values(Dict{
											Lit("failureThreshold"): Lit(1),
											Lit("httpGet"): Map(String()).Interface().Values(Dict{
												Lit("path"):   Lit("/readyz"),
												Lit("port"):   Lit(8081),
												Lit("scheme"): Lit("HTTP"),
											}),
											Lit("initialDelaySeconds"): Lit(1),
											Lit("periodSeconds"):       Lit(2),
											Lit("successThreshold"):    Lit(1),
											Lit("timeoutSeconds"):      Lit(1),
										}),
									}).Op(",").Line(),
								),
								Lit("restartPolicy"):                 Lit("Always"),
								Lit("terminationGracePeriodSeconds"): Lit(30),
								Lit("volumes"):                       Id("tpAuthVolumes"),
								Lit("imagePullSecrets"):              Id("imagePullSecrets"),
							}),
						}),
					}),
				}).Op(",").Line(),
			})
			g.Line()

			componentHook(
				g,
				Lit(fmt.Sprintf("threeport-%s-%s-controller", moduleNameKebab, objGroup.ControllerShortName)),
				Id(fmt.Sprintf("%sControllerDeploy", strcase.ToCamel(objGroup.ControllerShortName))),
			)
			g.If(List(Id("_"), Err()).Op(":=").Qual(
				"github.com/threeport/threeport/pkg/kube/v0",
				"CreateOrUpdateResource",
			).Call(
				Id(fmt.Sprintf(
					"%sControllerDeploy",
					strcase.ToCamel(objGroup.ControllerShortName),
				)),
				Id("i.KubeClient"),
				Op("*").Id("i.KubeRestMapper"),
			), Err().Op("!=").Nil()).Block(
				Return(Qual("fmt", "Errorf").Call(
					Lit(fmt.Sprintf(
						"failed to create/update %s controller deployment: %%w",
						objGroup.ControllerShortName,
					)),
					Err(),
				)),
			)
			g.Line()

			g.Comment("keep one controller pod through a voluntary disruption")
			g.If(Err().Op(":=").Qual(
				"github.com/threeport/threeport/pkg/threeport-installer/v0",
				"ApplyComponentDisruptionBudget",
			).Call(
				Id("i").Dot("KubeClient"),
				Id("i").Dot("KubeRestMapper"),
				Id("i").Dot("ModuleNamespace"),
				Lit(fmt.Sprintf(
					"threeport-%s-%s-controller",
					moduleNameKebab,
					objGroup.ControllerShortName,
				)),
				Id("replicas"),
			), Err().Op("!=").Nil()).Block(
				Return(Qual("fmt", "Errorf").Call(
					Lit(fmt.Sprintf(
						"failed to apply %s controller pod disruption budget: %%w",
						objGroup.ControllerShortName,
					)),
					Err(),
				)),
			)
			g.Line()
		}

		// emit a wait that GETs that path through the Threeport API until 200
		// the poll runs last so the API Service already exists
		// a 200 means the module is serving through the Threeport API proxy
		if readinessRoutePathConst != "" {
			readinessRoutePackage := fmt.Sprintf(
				"%s/pkg/api/%s",
				gen.ModulePath,
				readinessRouteVersion,
			)
			g.Comment("wait for the module API server to start serving")
			g.Qual("github.com/threeport/threeport/pkg/cli/v0", "Info").Call(
				Qual("fmt", "Sprintf").Call(
					Lit(fmt.Sprintf(
						"Waiting for %s module API to start running at %%s",
						moduleNameKebab,
					)),
					Id("i").Dot("ApiEndpoint"),
				),
			)
			g.Id("attemptsMax").Op(":=").Lit(60)
			g.Id("waitDurationSeconds").Op(":=").Lit(5)
			g.If(
				Err().Op(":=").Qual(
					"github.com/threeport/threeport/pkg/util/v0",
					"Retry",
				).Call(
					Line().Id("attemptsMax"),
					Line().Id("waitDurationSeconds"),
					Line().Func().Params().Error().Block(
						List(Id("_"), Err()).Op(":=").Qual(
							"github.com/threeport/threeport/pkg/client/lib/v0",
							"GetResponse",
						).Call(
							Line().Id("i").Dot("ApiClient"),
							Line().Qual("fmt", "Sprintf").Call(
								Lit("%s%s"),
								Id("i").Dot("ApiEndpoint"),
								Qual(readinessRoutePackage, readinessRoutePathConst),
							),
							Line().Qual("net/http", "MethodGet"),
							Line().Qual("bytes", "NewBuffer").Call(Index().Byte().Values()),
							Line().Map(String()).String().Values(),
							Line().Qual("net/http", "StatusOK"),
							Line(),
						),
						If(Err().Op("!=").Nil()).Block(
							Qual("github.com/threeport/threeport/pkg/cli/v0", "Info").Call(
								Qual("fmt", "Sprintf").Call(
									Lit("Connection attempt result: %s"),
									Err(),
								),
							),
							Return(Qual("fmt", "Errorf").Call(
								Lit(fmt.Sprintf(
									"failed to reach %s module API: %%w",
									moduleNameKebab,
								)),
								Err(),
							)),
						),
						Return(Nil()),
					),
					Line(),
				),
				Err().Op("!=").Nil(),
			).Block(
				Return(Qual("fmt", "Errorf").Call(
					Lit(fmt.Sprintf(
						"timed out after %%d seconds waiting for 200 response from %s module API: %%w",
						moduleNameKebab,
					)),
					Id("attemptsMax").Op("*").Id("waitDurationSeconds"),
					Err(),
				)),
			)
			g.Qual("github.com/threeport/threeport/pkg/cli/v0", "Info").Call(
				Lit(fmt.Sprintf(
					"%s module API is running",
					moduleNameCamel,
				)),
			)
			g.Line()
		}

		g.Comment("run the module's post-install hook, now the module API answers")
		g.If(Err().Op(":=").Id("i").Dot("Hooks").Dot("PostInstall").Call(Id("hookCtx")), Err().Op("!=").Nil()).Block(
			Return(Qual("fmt", "Errorf").Call(
				Lit("post-install hook failed: %w"),
				Err(),
			)),
		)
		g.Line()

		g.Comment("keep the install config in the control plane's namespace, so a later install")
		g.Comment("of this module can start from it.  A module that no longer has one removes what")
		g.Comment("an earlier version stored, which can hold secrets.  The hook is asked too, so an")
		g.Comment("install command that doesn't set InstallConfig removes nothing")
		g.If(Id("i").Dot("InstallConfig").Op("!=").Nil()).Block(
			If(Err().Op(":=").Qual(libPath, "StoreModuleInstallInputs").Call(
				Line().Id("i").Dot("KubeClient"),
				Line().Op("*").Id("i").Dot("KubeRestMapper"),
				Line().Id("i").Dot("ThreeportNamespace"),
				Line().Lit(moduleNameKebab),
				Line().Id("i").Dot("InstallConfig"),
				Line(),
			), Err().Op("!=").Nil()).Block(
				Return(Err()),
			),
		).Else().If(Id("i").Dot("Hooks").Dot("Config").Call().Op("==").Nil()).Block(
			If(Err().Op(":=").Qual(libPath, "DeleteModuleInstallInputs").Call(
				Line().Id("i").Dot("KubeClient"),
				Line().Id("i").Dot("ThreeportNamespace"),
				Line().Lit(moduleNameKebab),
				Line(),
			), Err().Op("!=").Nil()).Block(
				Return(Err()),
			),
		)
		g.Line()

		g.Return(Nil())
	})
	f.Line()

	uninstallFuncName := fmt.Sprintf("Uninstall%sModule", moduleNameCamel)
	f.Comment(fmt.Sprintf(
		"%s removes the %s module from the control plane the API client",
		uninstallFuncName,
		moduleNameKebab,
	))
	f.Comment("is connected to: its deployments, its tables unless KeepData is set, its")
	f.Comment("namespace and its registration.  It is refused while any object the module")
	f.Comment("serves exists.  One that was interrupted finishes when it is called again.")
	f.Func().Params(
		Id("i").Op("*").Id("Installer"),
	).Id(uninstallFuncName).Params().Error().Block(
		If(Err().Op(":=").Id("i").Dot("findThreeportNamespace").Call(), Err().Op("!=").Nil()).Block(
			Return(Err()),
		),
		Line(),
		Return(Qual(libPath, "UninstallModule").Call(Qual(libPath, "ModuleUninstall").Values(Dict{
			Id("Module"):        Lit(moduleNameKebab),
			Id("ModuleApiName"): Lit(moduleAPIName),
			Id("ApiServerName"): Id("apiServerName"),
			Id("ControllerNames"): Index().String().ValuesFunc(func(g *Group) {
				for _, objGroup := range gen.ApiObjectGroups {
					// skip if no controllers for this object group
					if len(objGroup.ReconciledObjects) == 0 {
						continue
					}
					g.Line().Lit(fmt.Sprintf(
						"threeport-%s-%s-controller",
						moduleNameKebab,
						objGroup.ControllerShortName,
					))
				}
				g.Line()
			}),
			Id("Objects"): Index().Qual(libPath, "ModuleObjectType").ValuesFunc(func(g *Group) {
				for _, objCollection := range gen.VersionedApiObjectCollections {
					for _, objGroup := range objCollection.VersionedApiObjectGroups {
						for _, apiObject := range objGroup.ApiObjects {
							g.Line().Qual(libPath, "ModuleObjects").Call(
								Lit(fmt.Sprintf("%s.%s", objCollection.Version, apiObject.TypeName)),
								Qual(
									fmt.Sprintf("%s/pkg/client/%s", gen.ModulePath, objCollection.Version),
									fmt.Sprintf("Get%s", pluralizeClient.Pluralize(apiObject.TypeName, 2, false)),
								),
							)
						}
					}
				}
				g.Line()
			}),
			Id("KeepData"): Id("i").Dot("KeepData"),
			Id("Hooks"):    Id("i").Dot("Hooks"),
			Id("Context"):  Id("i").Dot("hookContext").Call(),
		}))),
	)
	f.Line()

	f.Comment("getApiCa gets the Threeport API CA cert secret from the Kubernetes cluster")
	f.Comment("and returns the base 64 decoded string value for the CA cert and key.")
	f.Func().Params(Id("i").Op("*").Id("Installer")).Id("getApiCa").Params().Params(
		Index().Byte(),
		Index().Byte(),
		Error(),
	).Block(
		Comment("get secret resource"),
		List(Id("apiCaSecret"), Err()).Op(":=").Qual(
			"github.com/threeport/threeport/pkg/kube/v0",
			"GetResource",
		).Call(
			Line().Lit("core"),
			Line().Lit("v1"),
			Line().Lit("Secret"),
			Line().Id("i").Dot("ThreeportNamespace"),
			Line().Qual(
				"github.com/threeport/threeport/pkg/threeport-installer/v0",
				"ThreeportApiCaSecret",
			),
			Line().Id("i").Dot("KubeClient"),
			Line().Op("*").Id("i").Dot("KubeRestMapper"),
			Line(),
		),
		If(Err().Op("!=").Nil()).Block(
			Return(
				Index().Byte().Values(),
				Index().Byte().Values(),
				Qual("fmt", "Errorf").Call(
					Lit("failed to get Threeport API CA secret from Kubernetes cluster: %w"), Err(),
				),
			),
		),
		Line(),
		Comment("retrieve 'data' field"),
		List(Id("data"), Id("found"), Err()).Op(":=").Qual(
			"k8s.io/apimachinery/pkg/apis/meta/v1/unstructured",
			"NestedMap",
		).Call(Id("apiCaSecret").Dot("Object"), Lit("data")),
		If(Err().Op("!=").Nil()).Block(
			Return(
				Index().Byte().Values(),
				Index().Byte().Values(),
				Qual("fmt", "Errorf").Call(
					Lit("failed to retrieve 'data' field: %w"), Err(),
				),
			),
		),
		If(Op("!").Id("found")).Block(
			Return(
				Index().Byte().Values(),
				Index().Byte().Values(),
				Qual("fmt", "Errorf").Call(
					Lit("'data' field not found in the secret"),
				),
			),
		),
		Line(),
		Comment("extract and decode tls.crt"),
		List(
			Id("tlsCrtBase64"),
			Id("found"),
		).Op(":=").Id("data").Index(Lit("tls.crt")).Assert(String()),
		If(Op("!").Id("found")).Block(
			Return(
				Index().Byte().Values(),
				Index().Byte().Values(),
				Qual("fmt", "Errorf").Call(
					Lit("'tls.crt' not found in the secret data"),
				),
			),
		),
		List(
			Id("tlsCrtBytes"),
			Err(),
		).Op(":=").Qual(
			"encoding/base64",
			"StdEncoding",
		).Dot("DecodeString").Call(Id("tlsCrtBase64")),
		If(Err().Op("!=").Nil()).Block(
			Return(
				Index().Byte().Values(),
				Index().Byte().Values(),
				Qual("fmt", "Errorf").Call(
					Lit("failed to decode 'tls.crt': %w"), Err(),
				),
			),
		),
		Line(),
		Comment("extract and decode tls.key"),
		List(
			Id("tlsKeyBase64"),
			Id("found"),
		).Op(":=").Id("data").Index(Lit("tls.key")).Assert(String()),
		If(Op("!").Id("found")).Block(
			Return(
				Index().Byte().Values(),
				Index().Byte().Values(),
				Qual("fmt", "Errorf").Call(
					Lit("'tls.key' not found in the secret data"),
				),
			),
		),
		List(
			Id("tlsKeyBytes"),
			Err(),
		).Op(":=").Qual(
			"encoding/base64",
			"StdEncoding",
		).Dot("DecodeString").Call(Id("tlsKeyBase64")),
		If(Err().Op("!=").Nil()).Block(
			Return(
				Index().Byte().Values(),
				Index().Byte().Values(),
				Qual("fmt", "Errorf").Call(
					Lit("failed to decode 'tls.key': %w"), Err(),
				),
			),
		),
		Line(),
		Return(Id("tlsCrtBytes"), Id("tlsKeyBytes"), Nil()),
	)
	f.Line()

	f.Comment("loadApiCa takes the PEM encoded CA cert and key as strings and returns the")
	f.Comment("x509.Certificate and rsa.PrivateKey objects.")
	f.Func().Id("loadApiCa").Params(Id("caCertPem"), Id("caKeyPem").Index().Byte()).Params(
		Op("*").Qual(
			"crypto/x509",
			"Certificate",
		), Op("*").Qual(
			"crypto/rsa",
			"PrivateKey",
		), Error(),
	).Block(
		Comment("decode PEM to extract the certificate"),
		List(Id("block"), Op("_")).Op(":=").Qual(
			"encoding/pem",
			"Decode",
		).Call(Id("caCertPem")),
		If(Id("block").Op("==").Nil().Op("||").Id("block").Dot("Type").Op("!=").Lit("CERTIFICATE")).Block(
			Return(
				Nil(),
				Nil(),
				Qual("fmt", "Errorf").Call(Lit("failed to decode CA certificate PEM")),
			),
		),
		Line(),
		Comment("Parse the certificate"),
		List(Id("caCert"), Err()).Op(":=").Qual(
			"crypto/x509",
			"ParseCertificate",
		).Call(Id("block").Dot("Bytes")),
		If(Err().Op("!=").Nil()).Block(
			Return(
				Nil(),
				Nil(),
				Qual("fmt", "Errorf").Call(Lit("failed to parse CA certificate: %w"), Err()),
			),
		),
		Line(),
		Comment("decode PEM to extract the private key"),
		List(Id("block"), Op("_")).Op("=").Qual(
			"encoding/pem",
			"Decode",
		).Call(Id("caKeyPem")),
		If(Id("block").Op("==").Nil().Op("||").Id("block").Dot("Type").Op("!=").Lit("RSA PRIVATE KEY")).Block(
			Return(
				Nil(),
				Nil(),
				Qual("fmt", "Errorf").Call(Lit("failed to decode CA private key PEM")),
			),
		),
		Line(),
		Comment("Parse the RSA private key"),
		List(Id("caPrivateKey"), Err()).Op(":=").Qual(
			"crypto/x509",
			"ParsePKCS1PrivateKey",
		).Call(Id("block").Dot("Bytes")),
		If(Err().Op("!=").Nil()).Block(
			Return(
				Nil(),
				Nil(),
				Qual("fmt", "Errorf").Call(Lit("failed to parse CA private key: %w"), Err()),
			),
		),
		Line(),
		Return(Id("caCert"), Id("caPrivateKey"), Nil()),
	)

	f.Comment("createAuthCertSecrets creates the Kubernetes secrets needed for a controller")
	f.Comment("to connect to the Threeport API.")
	f.Func().Params(Id("i").Op("*").Id("Installer")).Id("createAuthCertSecrets").Params(
		Id("caCert"), Id("clientCert"), Id("clientKey").String()).Params(Error()).Block(
		Var().Id("caCertSecret").Op("=").Op("&").Qual(
			"k8s.io/apimachinery/pkg/apis/meta/v1/unstructured",
			"Unstructured",
		).Values(Dict{
			Line().Id("Object"): Map(String()).Interface().Values(Dict{
				Lit("apiVersion"): Lit("v1"),
				Lit("kind"):       Lit("Secret"),
				Lit("type"):       Lit("Opaque"),
				Lit("metadata"): Map(String()).Interface().Values(Dict{
					Lit("name"):      Id("tpApiCaSecretName"),
					Lit("namespace"): Id("i").Dot("ModuleNamespace"),
				}),
				Lit("stringData"): Map(String()).Interface().Values(Dict{
					Line().Lit("tls.crt"): Id("caCert").Op(",").Line(),
				}),
			}).Op(",").Line(),
		}),
		If(List(Id("_"), Err()).Op(":=").Qual(
			"github.com/threeport/threeport/pkg/kube/v0",
			"CreateOrUpdateResource",
		).Call(
			Id("caCertSecret"),
			Id("i").Dot("KubeClient"),
			Op("*").Id("i").Dot("KubeRestMapper"),
		), Err().Op("!=").Nil()).Block(
			Return(Qual("fmt", "Errorf").Call(
				Lit(fmt.Sprintf(
					"failed to create/update %s CA cert secret: %%w",
					moduleNameKebab,
				)),
				Err(),
			)),
		),
		Line(),
		Var().Id("clientCertSecret").Op("=").Op("&").Qual(
			"k8s.io/apimachinery/pkg/apis/meta/v1/unstructured",
			"Unstructured",
		).Values(Dict{
			Line().Id("Object"): Map(String()).Interface().Values(Dict{
				Lit("apiVersion"): Lit("v1"),
				Lit("kind"):       Lit("Secret"),
				Lit("type"):       Lit("kubernetes.io/tls"),
				Lit("metadata"): Map(String()).Interface().Values(Dict{
					Lit("name"):      Id("tpApiCertSecretName"),
					Lit("namespace"): Id("i").Dot("ModuleNamespace"),
				}),
				Lit("stringData"): Map(String()).Interface().Values(Dict{
					Lit("tls.crt"): Id("clientCert"),
					Lit("tls.key"): Id("clientKey"),
				}),
			}).Op(",").Line(),
		}),
		If(List(Id("_"), Err()).Op(":=").Qual(
			"github.com/threeport/threeport/pkg/kube/v0",
			"CreateOrUpdateResource",
		).Call(
			Id("clientCertSecret"),
			Id("i").Dot("KubeClient"),
			Op("*").Id("i").Dot("KubeRestMapper"),
		), Err().Op("!=").Nil()).Block(
			Return(Qual("fmt", "Errorf").Call(
				Lit(fmt.Sprintf(
					"failed to create/update %s client cert secret: %%w",
					moduleNameKebab,
				)),
				Err(),
			)),
		),
		Line(),
		Return(Nil()),
	)
	f.Line()

	f.Comment("getTpAuthVolumes returns the volumes for the CA and client certs needed for a")
	f.Comment("controller to authenticate to the Threeport API.")
	f.Func().Id("getTpAuthVolumes").Params().Params(Index().Interface()).Block(
		Return(Index().Interface().Values(
			Line().Map(String()).Interface().Values(Dict{
				Lit("name"): Id("tpApiCaSecretName"),
				Lit("secret"): Map(String()).Interface().Values(Dict{
					Line().Lit("secretName"): Id("tpApiCaSecretName").Op(",").Line(),
				}),
			}),
			Line().Map(String()).Interface().Values(Dict{
				Lit("name"): Id("tpApiCertSecretName"),
				Lit("secret"): Map(String()).Interface().Values(Dict{
					Line().Lit("secretName"): Id("tpApiCertSecretName").Op(",").Line(),
				}),
			}).Op(",").Line(),
		)),
	)
	f.Line()

	f.Comment("getTpAuthVolumeMounts returns the volume mounts for the CA and client certs needed")
	f.Comment("for a controller to authenticate to the Threeport API.")
	f.Func().Id("getTpAuthVolumeMounts").Params().Params(Index().Interface()).Block(
		Return(Index().Interface().Values(
			Line().Map(String()).Interface().Values(Dict{
				Lit("name"):      Id("tpApiCaSecretName"),
				Lit("mountPath"): Lit("/etc/threeport/ca"),
			}),
			Line().Map(String()).Interface().Values(Dict{
				Lit("name"):      Id("tpApiCertSecretName"),
				Lit("mountPath"): Lit("/etc/threeport/cert"),
			}).Op(",").Line(),
		)),
	)

	// write code to file if not excluded by SDK config
	genFilepath := installerFilepath
	if util.IsExcluded(sdkConfig.ExcludeFiles, genFilepath) {
		cli.Info(fmt.Sprintf("source code generation skipped for %s", genFilepath))
		if sdkConfig.Installer.Hooks != nil {
			cli.Info(fmt.Sprintf(
				"warning: Installer.Hooks is set but %s is excluded, so the hooks never run",
				genFilepath,
			))
		}
	} else {
		_, err := util.WriteCodeToFile(f, genFilepath, true)
		if err != nil {
			return fmt.Errorf("failed to write generated code to file %s: %w", genFilepath, err)
		}
		cli.Info(fmt.Sprintf("source code for installer package written to %s", genFilepath))
	}

	return nil
}
