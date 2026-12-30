package cli

import (
	. "github.com/dave/jennifer/jen"

	installer "github.com/threeport/threeport/pkg/threeport-installer/v0"
)

// The install and uninstall commands connect to a control plane the same way.
// The functions here return the statements that do it, for the body of a
// command's Run function.

// controlPlaneContext returns the statements that declare apiClient,
// apiEndpoint, requestedControlPlane, kubeRuntimes, threeportConfig and
// encryptionKey, for the control plane the user's flags and config select.
func controlPlaneContext() []Code {
	return []Code{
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
	}
}

// controlPlaneKubeClient returns the statements that declare authEnabled,
// dynamicInterface and restMapper.  They go after those of controlPlaneContext.
func controlPlaneKubeClient() []Code {
	return []Code{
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
	}
}
