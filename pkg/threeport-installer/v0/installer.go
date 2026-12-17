package v0

import (
	"time"

	v0 "github.com/threeport/threeport/pkg/api/v0"
)

type InstallerOption func(o *Options)

type CustomInstallFunction func(*v0.KubernetesRuntimeInstance, *ControlPlaneInstaller) error

type Options struct {
	// Name of the control plane being installed, by default it is Threeport.
	Name string

	// Namespace of the control plane
	Namespace string

	// The namespace to copy the CA and encryption key from
	FromNamespace string

	// The control plane name stored in the backup
	SourceName string

	// Whether this install restores a database and creates deployments with no pods
	HoldReplicasForRestore bool

	// The file holding the CA certificate to install
	CACertFile string

	// The file holding the CA private key to install
	CAKeyFile string

	// The file holding the encryption key to install
	EncryptionKeyFile string

	// The choice to leave controllers stopped after a restore
	RestoreControllersStopped bool

	// A function that is run prior to installing the components for the control plane.
	PreInstallFunction CustomInstallFunction

	// A function that is run after installing the components for the control plane.
	PostInstallFunction CustomInstallFunction

	// List of controllers to install as part of the control plane
	ControllerList []*v0.ControlPlaneComponent

	// The controller group list stored on the self instance
	Apis string

	// Info for the Rest Api being installed
	RestApiInfo *v0.ControlPlaneComponent

	// Additionl init containers for rest api
	RestApiAdditionalInitContainers []map[string]interface{}

	// Info for the Database migrator being installed for the Rest Api
	DatabaseMigratorInfo *v0.ControlPlaneComponent

	// Info for the agent being installed
	AgentInfo *v0.ControlPlaneComponent

	// A boolean used to indicate whether the installer is being run from within threeport itself such as a reconciler
	InThreeport bool

	// CreateOrUpdate Kube resources during install. If true, resources will be updated if they already exist. If false, an error will occur if a resource already exists.
	CreateOrUpdateKubeResources bool

	// Installer option to determine if auth is enabled/disabled
	AuthEnabled bool

	// The AWS config profile to draw credentials from when using eks provider.
	AwsConfigProfile string

	// Retrieve AWS credentials from environment variables when using eks provider.
	AwsConfigEnv bool

	// AWS region code to install threeport control plane in.
	AwsRegion string

	// OCI region code to install threeport control plane in.
	OciRegion string

	// The OCI config profile to draw credentials from when using oke provider.
	OciConfigProfile string

	// The OCI compartment OCID to install threeport control plane in.
	OciCompartmentOcid string

	// The Kubernetes minor version of the cluster tptctl creates on EKS, GKE or
	// OKE, such as "1.36".  Empty uses the default version.
	KubernetesVersion string

	// The Google Cloud project ID where the cluster infra is provisioned.
	GcpProjectId string

	// The Google Cloud region where the cluster infra is provisioned.
	GcpRegion string

	// The GCP service account email for Workload Identity. When set, the
	// gcp-controller's Kubernetes ServiceAccount will be annotated to use
	// this GCP service account via Workload Identity.
	GcpServiceAccountEmail string

	// The region of the bucket a production GKE control plane's database is
	// backed up to.  Empty uses the default for the cluster's region.
	GcpBackupRegion string

	// The bucket the database is backed up to, set once it is provisioned.
	// When set, the database runs scheduled backups into it.
	GcpBackupBucket string

	// Whether tearing the control plane down also deletes its backup bucket
	// and every backup in it.
	DeleteBackups bool

	// Path to config file for threeport
	CfgFile string

	// The root domain name to use for the Threeport API. Requires a public hosted zone in AWS Route53. A subdomain for the Threeport API will be added to the root domain.
	CreateRootDomain string

	// Email address of control plane admin. Provided to TLS provider.
	CreateAdminEmail string

	// Bool used to indicate whether installing in Dev environment or not
	DevEnvironment bool

	// EncryptionKey is the key used to encrypt and decrypt sensitive fields.
	EncryptionKey string

	// Overwrite any applicable config entries
	ForceOverwriteConfig bool

	// Name of the Control Plane being installed
	ControlPlaneName string

	// InfraProvider to instal control plane on e.g. kind, eks etc
	InfraProvider string

	// Path to kube config
	KubeconfigPath string

	// Number of additional worker nodes to deploy. Only applies to kind provider. (default is 0)
	NumWorkerNodes int

	// Path to infra provider config directory where cloud infra inventory is saved.
	ProviderConfigDir string

	// Path to threeport repository root
	ThreeportPath string

	// If true, run in debug mode. Appropriate for development environments only.
	Debug bool

	// If true, infrastructure is not provisioned, control plane is installed on existing infra.
	ControlPlaneOnly bool

	// Name of an existing kubernetes cluster to install the control plane on. Only applies
	// when ControlPlaneOnly is true.
	ClusterName string

	// If true, only infrastructure is provisioned.
	InfraOnly bool

	// Port mappings for kind infra provider
	KindPortMappings []string

	// The CIDR blocks allowed to reach the control plane cluster's Kubernetes
	// API.  Empty leaves it open to every address.
	K8sApiAllowedCidrs []string

	// If true, the control plane cluster's Kubernetes API has no public IP
	// endpoint.  Supported on GKE only.
	PrivateK8sApi bool

	// The host port to publish the Threeport API on for a local control plane.
	// Zero means the default for the auth setting applies.
	ApiPort int

	// If true, a cloud load balancer is provisioned for the threeport API.
	RestApiLoadBalancer bool

	// The address, as host:port, at which the threeport API is reachable from
	// outside the cluster that hosts it.  Empty when the API is only reachable
	// inside its own cluster.  It is recorded in the controller config so a
	// controller can hand the address to agents installed on other clusters.
	ExternalApiEndpoint string

	// The address, as host:port, the threeport agent is told to report to.
	// Empty leaves the agent on its default, the API's in-cluster service,
	// which only resolves on the cluster that hosts the control plane.
	AgentApiServer string

	// If true, the compute space install leaves the threeport agent out.  For a
	// cluster whose control plane has no address to give an agent, one installed
	// anyway could only crash-loop.
	SkipAgent bool

	// verbose logging
	Verbose bool

	// provide any additional conditions to be added to aws IRSA
	AdditionalAwsIrsaConditions []string

	// A general map to pass around information between various install phases.
	AdditionalOptions map[string]interface{}

	// Automatically tear down control plane resources if an error is encountered.
	TeardownOnFailure bool

	// How long to wait for the threeport API to answer after install.  Zero
	// uses the default.
	APIWaitTimeout time.Duration

	// NamespacePresence records whether the control plane namespace was
	// already in the cluster when this install started. A teardown that
	// leaves the cluster in place must not delete a namespace it did not
	// create: on a reapply with --control-plane-only that namespace holds a
	// running control plane, and removing it removes the database with it.
	// Until CheckNamespacePresence has found out, it is unknown, which a
	// teardown treats as present. One that deletes the cluster deletes the
	// namespace first regardless.
	NamespacePresence NamespacePresence

	// Create and connect local container registry for local control plane
	// clusters.
	LocalRegistry bool

	// The tier written on the control plane namespace when that namespace is created
	// A later install leaves an existing namespace, and its tier label, unchanged
	Tier ControlPlaneTier

	// NetworkCidr is the network range of the cluster tptctl up creates for
	// the control plane, recorded on its kubernetes runtime instance, and
	// with --control-plane-only the existing cluster's, recorded so no
	// runtime is allocated it.  Empty records none.
	NetworkCidr string

	// NetworkCidrPool is the pool the control plane allocates its runtimes'
	// network ranges from.  Empty is the default pool.
	NetworkCidrPool []string

	// MessageBrokerStorageSize and DatabaseStorageSize set the volume each
	// message broker server and each database node stores its data on, as
	// Kubernetes quantities such as 250Gi.  Empty uses the tier's default:
	// 5Gi and 20Gi on the development tier, 250Gi and 1Ti on production.
	// They size the volumes a new install creates: an install's existing
	// volumes keep their size, and are grown by resizing their claims.
	MessageBrokerStorageSize string
	DatabaseStorageSize      string

	// ApiReplicas and ControllerReplicas set how many replicas the API server
	// and each controller run.  Zero uses the tier's default: one on the
	// development tier and two on production.
	ApiReplicas        int
	ControllerReplicas int

	// ComponentResources overrides the CPU and memory a component's container
	// requests and is limited to, keyed by component name, e.g. "rest-api",
	// "agent", "database-migrator" or a controller's name.  A value left empty
	// keeps the default from DefaultComponentResources.
	ComponentResources map[string]ContainerResources

	// PaginationMode sets the REST API server's pagination strategy through
	// the `-pagination-mode` flag. Accepted values are `as-of-system-time`
	// and `materialized-view`. A nil or empty value omits the flag, so the
	// API server applies its own default.
	PaginationMode *string
}

type ControlPlaneInstaller struct {
	Opts Options

	// The current genesis row a restore writes onto the copied row
	Genesis *v0.ControlPlaneInstance
}

func (cpi *ControlPlaneInstaller) SetAllImageRepo(imageRepo string) {
	for _, c := range cpi.Opts.ControllerList {
		c.ImageNamespace = imageRepo
	}
	cpi.Opts.RestApiInfo.ImageNamespace = imageRepo
	cpi.Opts.AgentInfo.ImageNamespace = imageRepo
	cpi.Opts.DatabaseMigratorInfo.ImageNamespace = imageRepo
}

func (cpi *ControlPlaneInstaller) SetAllImageTags(imageTag string) {
	for _, c := range cpi.Opts.ControllerList {
		c.ImageTag = imageTag
	}
	cpi.Opts.RestApiInfo.ImageTag = imageTag
	cpi.Opts.AgentInfo.ImageTag = imageTag
	cpi.Opts.DatabaseMigratorInfo.ImageTag = imageTag
}

func Name(n string) InstallerOption {
	return func(o *Options) {
		o.Name = n
	}
}

func Namespace(n string) InstallerOption {
	return func(o *Options) {
		o.Namespace = n
	}
}

func RestApi(r *v0.ControlPlaneComponent) InstallerOption {
	return func(o *Options) {
		o.RestApiInfo = r
	}
}

func CustomController(c *v0.ControlPlaneComponent) InstallerOption {
	return func(o *Options) {
		o.ControllerList = append(o.ControllerList, c)
	}
}

func CustomControllers(c []*v0.ControlPlaneComponent) InstallerOption {
	return func(o *Options) {
		o.ControllerList = append(o.ControllerList, c...)
	}
}

func PreInstallFunction(f CustomInstallFunction) InstallerOption {
	return func(o *Options) {
		o.PreInstallFunction = f
	}
}

func PostInstallFunction(f CustomInstallFunction) InstallerOption {
	return func(o *Options) {
		o.PostInstallFunction = f
	}
}

func defaultInstallFunction(kubernetesRuntimeInstance *v0.KubernetesRuntimeInstance, cpi *ControlPlaneInstaller) error {
	return nil
}

// defaultOptions returns the installer options every installer starts from.
//
// Each call builds the options afresh, components included. The package-level
// components hold the defaults and nothing writes to them: an installer that
// shared them would pass one control plane's overrides on to every installer
// built after it in the same process.
func defaultOptions() Options {
	return Options{
		Name:                        ControlPlaneName,
		Namespace:                   ControlPlaneNamespace,
		ControllerList:              copyComponents(ThreeportControllerList),
		RestApiInfo:                 copyComponent(ThreeportRestApi),
		DatabaseMigratorInfo:        copyComponent(DatabaseMigrator),
		AgentInfo:                   copyComponent(ThreeportAgent),
		PreInstallFunction:          defaultInstallFunction,
		PostInstallFunction:         defaultInstallFunction,
		InThreeport:                 false,
		AdditionalAwsIrsaConditions: make([]string, 0),
		AdditionalOptions:           make(map[string]interface{}),
	}
}

func NewInstaller(os ...InstallerOption) *ControlPlaneInstaller {
	opts := defaultOptions()
	for _, o := range os {
		o(&opts)
	}

	return &ControlPlaneInstaller{
		Opts: opts,
	}
}

// NamespacePresence is whether the control plane namespace was in the cluster
// when an install started.
type NamespacePresence int

const (
	// NamespacePresenceUnknown is the state before CheckNamespacePresence
	// has found out, or after it failed to.  A teardown leaves the namespace
	// alone, since it can't tell that this install created it.
	NamespacePresenceUnknown NamespacePresence = iota

	// NamespaceAbsent means this install creates the namespace.
	NamespaceAbsent

	// NamespacePresent means the namespace was already there.
	NamespacePresent
)
