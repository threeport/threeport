package v0

import (
	"fmt"

	"github.com/threeport/threeport/internal/version"
	v0 "github.com/threeport/threeport/pkg/api/v0"
)

const (
	// Official image registry and namespace for threeport images
	ThreeportImageNamespace = "ghcr.io/threeport"

	// Development image namespace used for local development
	DevImageNamespace = "localhost:5001"

	// Official image names for threeport control plane components
	ThreeportAPIImage                          = "threeport-rest-api"
	ThreeportDatabaseMigratorImage             = "threeport-database-migrator"
	ThreeportKubernetesWorkloadControllerImage = "threeport-kubernetes-workload-controller"
	ThreeportKubernetesRuntimeControllerImage  = "threeport-kubernetes-runtime-controller"
	ThreeportControlPlaneControllerImage       = "threeport-control-plane-controller"
	ThreeportAwsControllerImage                = "threeport-aws-controller"
	ThreeportOciControllerImage                = "threeport-oci-controller"
	ThreeportGcpControllerImage                = "threeport-gcp-controller"
	ThreeportGatewayControllerImage            = "threeport-gateway-controller"
	ThreeportHelmWorkloadControllerImage       = "threeport-helm-workload-controller"
	ThreeportTerraformControllerImage          = "threeport-terraform-controller"
	ThreeportObservabilityControllerImage      = "threeport-observability-controller"
	ThreeportSecretControllerImage             = "threeport-secret-controller"
	ThreeportMachineRuntimeControllerImage     = "threeport-machine-runtime-controller"
	ThreeportMachineWorkloadControllerImage    = "threeport-machine-workload-controller"
	ThreeportAgentImage                        = "threeport-agent"

	// Name of threeport control plane components
	ThreeportRestApiName                      = "rest-api"
	ThreeportDatabaseMigratorName             = "database-migrator"
	ThreeportKubernetesWorkloadControllerName = "kubernetes-workload-controller"
	ThreeportKubernetesRuntimeControllerName  = "kubernetes-runtime-controller"
	ThreeportControlPlaneControllerName       = "control-plane-controller"
	ThreeportAwsControllerName                = "aws-controller"
	ThreeportOciControllerName                = "oci-controller"
	ThreeportGcpControllerName                = "gcp-controller"
	ThreeportGatewayControllerName            = "gateway-controller"
	ThreeportHelmWorkloadControllerName       = "helm-workload-controller"
	ThreeportTerraformControllerName          = "terraform-controller"
	ThreeportObservabilityControllerName      = "observability-controller"
	ThreeportSecretControllerName             = "secret-controller"
	ThreeportMachineRuntimeControllerName     = "machine-runtime-controller"
	ThreeportMachineWorkloadControllerName    = "machine-workload-controller"
	ThreeportAgentName                        = "agent"

	// The container within a component's pod that carries the component's own
	// image.
	//
	// A controller's container is named after the controller, but the API
	// server and the agent are not: their pods were written by hand rather
	// than from the controller template, so the container names differ from
	// the component names. Anything that has to find that container -
	// retagging it on an upgrade, for one - needs the name the manifest
	// actually uses. Looking it up by position instead is what turns adding
	// a sidecar or an init container into a crash.
	ThreeportApiServerContainerName        = "api-server"
	ThreeportAgentContainerName            = "manager"
	ThreeportDatabaseMigratorContainerName = "database-migrator"

	// Endpoint for threeport API when running locally
	ThreeportLocalAPIEndpoint = "localhost"

	// Name of Kubernetes service resource for threeport API
	ThreeportAPIServiceResourceName = "threeport-api-server"

	// Name of Kubernetes deployment resource for threeport agent
	ThreeportAgentDeployName = "threeport-agent"

	// Cockroach db image tag
	DatabaseImageTag = "v25.2.31"

	// The default Kubernetes namespace in which the threeport control plane is
	// installed
	ControlPlaneNamespace = "threeport-control-plane"

	// Namespace for the support services operator and the workload-cluster agent.
	// A host cluster keeps its agent in the control plane namespace.
	RuntimeNamespace = "threeport-runtime"

	ControlPlaneName = "threeport"

	// The maximum length of a threeport instance name is currently limited by
	// the length of role names in AWS which must include the threeport instance
	// name to preserve global uniqueness.
	// * AWS role name max length = 64 chars
	// * Allow 15 chars for role name prefixes (defined in pkg/aws/v0)
	// * Allow 10 chars for "threeport-" prefix
	InstanceNameMaxLength = 30

	// the canonical values live on the API object these describe
	ControlPlaneTierDev  = v0.ControlPlaneTierDevelopment
	ControlPlaneTierProd = v0.ControlPlaneTierProduction
)

var enabled bool = true

var ThreeportControllerList []*v0.ControlPlaneComponent = []*v0.ControlPlaneComponent{
	{
		Name:               ThreeportKubernetesWorkloadControllerName,
		BinaryName:         ThreeportKubernetesWorkloadControllerName,
		ImageName:          ThreeportKubernetesWorkloadControllerImage,
		ImageNamespace:     ThreeportImageNamespace,
		ImageTag:           version.GetVersion(),
		ServiceAccountName: ThreeportKubernetesWorkloadControllerName,
		Enabled:            &enabled,
	},
	{
		Name:               ThreeportKubernetesRuntimeControllerName,
		BinaryName:         ThreeportKubernetesRuntimeControllerName,
		ImageName:          ThreeportKubernetesRuntimeControllerImage,
		ImageNamespace:     ThreeportImageNamespace,
		ImageTag:           version.GetVersion(),
		ServiceAccountName: ThreeportKubernetesRuntimeControllerName,
		Enabled:            &enabled,
	},
	{
		Name:               ThreeportAwsControllerName,
		BinaryName:         ThreeportAwsControllerName,
		ImageName:          ThreeportAwsControllerImage,
		ImageNamespace:     ThreeportImageNamespace,
		ImageTag:           version.GetVersion(),
		ServiceAccountName: ThreeportAwsControllerName,
		Enabled:            &enabled,
	},
	{
		Name:               ThreeportOciControllerName,
		BinaryName:         ThreeportOciControllerName,
		ImageName:          ThreeportOciControllerImage,
		ImageNamespace:     ThreeportImageNamespace,
		ImageTag:           version.GetVersion(),
		ServiceAccountName: ThreeportOciControllerName,
		Enabled:            &enabled,
	},
	{
		Name:               ThreeportGcpControllerName,
		BinaryName:         ThreeportGcpControllerName,
		ImageName:          ThreeportGcpControllerImage,
		ImageNamespace:     ThreeportImageNamespace,
		ImageTag:           version.GetVersion(),
		ServiceAccountName: ThreeportGcpControllerName,
		Enabled:            &enabled,
	},
	{
		Name:               ThreeportGatewayControllerName,
		BinaryName:         ThreeportGatewayControllerName,
		ImageName:          ThreeportGatewayControllerImage,
		ImageNamespace:     ThreeportImageNamespace,
		ImageTag:           version.GetVersion(),
		ServiceAccountName: ThreeportGatewayControllerName,
		Enabled:            &enabled,
	},
	{
		Name:               ThreeportControlPlaneControllerName,
		BinaryName:         ThreeportControlPlaneControllerName,
		ImageName:          ThreeportControlPlaneControllerImage,
		ImageNamespace:     ThreeportImageNamespace,
		ImageTag:           version.GetVersion(),
		ServiceAccountName: ThreeportControlPlaneControllerName,
		Enabled:            &enabled,
	},
	{
		Name:               ThreeportHelmWorkloadControllerName,
		BinaryName:         ThreeportHelmWorkloadControllerName,
		ImageName:          ThreeportHelmWorkloadControllerImage,
		ImageNamespace:     ThreeportImageNamespace,
		ImageTag:           version.GetVersion(),
		ServiceAccountName: ThreeportHelmWorkloadControllerName,
		Enabled:            &enabled,
	},
	{
		Name:               ThreeportTerraformControllerName,
		BinaryName:         ThreeportTerraformControllerName,
		ImageName:          ThreeportTerraformControllerImage,
		ImageNamespace:     ThreeportImageNamespace,
		ImageTag:           version.GetVersion(),
		ServiceAccountName: ThreeportTerraformControllerName,
		Enabled:            &enabled,
	},
	{
		Name:               ThreeportObservabilityControllerName,
		BinaryName:         ThreeportObservabilityControllerName,
		ImageName:          ThreeportObservabilityControllerImage,
		ImageNamespace:     ThreeportImageNamespace,
		ImageTag:           version.GetVersion(),
		ServiceAccountName: ThreeportObservabilityControllerName,
		Enabled:            &enabled,
	},
	{
		Name:               ThreeportSecretControllerName,
		BinaryName:         ThreeportSecretControllerName,
		ImageName:          ThreeportSecretControllerImage,
		ImageNamespace:     ThreeportImageNamespace,
		ImageTag:           version.GetVersion(),
		ServiceAccountName: ThreeportSecretControllerName,
		Enabled:            &enabled,
	},
	{
		Name:               ThreeportMachineRuntimeControllerName,
		BinaryName:         ThreeportMachineRuntimeControllerName,
		ImageName:          ThreeportMachineRuntimeControllerImage,
		ImageNamespace:     ThreeportImageNamespace,
		ImageTag:           version.GetVersion(),
		ServiceAccountName: ThreeportMachineRuntimeControllerName,
		Enabled:            &enabled,
	},
	{
		Name:               ThreeportMachineWorkloadControllerName,
		BinaryName:         ThreeportMachineWorkloadControllerName,
		ImageName:          ThreeportMachineWorkloadControllerImage,
		ImageNamespace:     ThreeportImageNamespace,
		ImageTag:           version.GetVersion(),
		ServiceAccountName: ThreeportMachineWorkloadControllerName,
		Enabled:            &enabled,
	},
}

var ThreeportRestApi *v0.ControlPlaneComponent = &v0.ControlPlaneComponent{
	Name:                ThreeportRestApiName,
	BinaryName:          ThreeportRestApiName,
	ImageName:           ThreeportAPIImage,
	ImageNamespace:      ThreeportImageNamespace,
	ImageTag:            version.GetVersion(),
	ServiceAccountName:  ThreeportRestApiName,
	ServiceResourceName: ThreeportAPIServiceResourceName,
	Enabled:             &enabled,
}

var ThreeportAgent *v0.ControlPlaneComponent = &v0.ControlPlaneComponent{
	Name:               ThreeportAgentName,
	BinaryName:         ThreeportAgentName,
	ImageName:          ThreeportAgentImage,
	ImageNamespace:     ThreeportImageNamespace,
	ImageTag:           version.GetVersion(),
	ServiceAccountName: ThreeportAgentName,
	Enabled:            &enabled,
}

var DatabaseMigrator *v0.ControlPlaneComponent = &v0.ControlPlaneComponent{
	Name:           ThreeportDatabaseMigratorName,
	BinaryName:     ThreeportDatabaseMigratorName,
	ImageName:      ThreeportDatabaseMigratorImage,
	ImageNamespace: ThreeportImageNamespace,
	ImageTag:       version.GetVersion(),
}

// ControlPlaneTier denotes what level of availability and data retention is
// employed for an installation of a threeport control plane.
type ControlPlaneTier string

// ControlPlane is an instance of a threeport control plane.
type ControlPlane struct {
	InfraProvider v0.KubernetesRuntimeInfraProvider
	Tier          ControlPlaneTier
}

// DefaultControlPlaneTier is the tier a control plane is installed at when
// none is asked for, on every provider.
//
// Production is opted into with --tier production, never defaulted into. On a
// cloud provider it is not only higher replica counts but real resources and
// cost - on GKE a cross-region backup bucket and recurring database backups -
// and a first install, most often a trial, should be the cheap, disposable
// one unless the operator says otherwise.
const DefaultControlPlaneTier = ControlPlaneTierDev

// ValidateTierForProvider rejects a provider and tier that cannot go together.
//
// kind is a local, single-node, ephemeral cluster. The tier gates replica
// counts, database topology and backups, none of which kind can honour, so
// accepting production there would report a production control plane and
// install a development one.
//
// Both install paths reach this. The genesis path arrives from command flags,
// before any infrastructure exists; a child control plane arrives from the
// tier recorded on its definition and the runtime it is being installed onto,
// which are two values that were never compared until they met here. It is
// one rule either way, so it is written once - a second copy is a second
// thing to keep in step, and the pairing it describes does not change with
// the path that found it.
func ValidateTierForProvider(infraProvider, tier string) error {
	if infraProvider == v0.KubernetesRuntimeInfraProviderKind && tier == ControlPlaneTierProd {
		return fmt.Errorf(
			"the %s provider cannot run a %s tier control plane - it is a local, single-node cluster",
			v0.KubernetesRuntimeInfraProviderKind, ControlPlaneTierProd,
		)
	}

	return nil
}

// AllControlPlaneComponents returns a list of all control plane components.
func AllControlPlaneComponents() []*v0.ControlPlaneComponent {
	allControlPlaneComponents := make([]*v0.ControlPlaneComponent, 0, len(ThreeportControllerList)+2)
	allControlPlaneComponents = append(allControlPlaneComponents, ThreeportControllerList...)
	allControlPlaneComponents = append(allControlPlaneComponents, ThreeportRestApi)
	allControlPlaneComponents = append(allControlPlaneComponents, ThreeportAgent)
	return allControlPlaneComponents
}

// ThreeportApiAltNames returns a list of alternative names for the threeport API server certificate.
func ThreeportApiAltNames(namespace string) []string {
	return []string{
		ThreeportAPIServiceResourceName,
		fmt.Sprintf("%s.%s", ThreeportAPIServiceResourceName, namespace),
		fmt.Sprintf("%s.%s.svc", ThreeportAPIServiceResourceName, namespace),
		fmt.Sprintf("%s.%s.svc.cluster", ThreeportAPIServiceResourceName, namespace),
		fmt.Sprintf("%s.%s.svc.cluster.local", ThreeportAPIServiceResourceName, namespace),
	}
}
