package v0

import (
	"errors"
	"fmt"
	"net/http"
	"os"
	"path/filepath"
	"strings"

	"github.com/aws/aws-sdk-go-v2/aws"
	"github.com/aws/aws-sdk-go-v2/service/sts"
	"github.com/mitchellh/go-homedir"
	"github.com/spf13/cobra"
	"github.com/spf13/viper"

	"github.com/threeport/threeport/internal/provider"
	v0 "github.com/threeport/threeport/pkg/api/v0"
	tpaws "github.com/threeport/threeport/pkg/aws/v0"
	client_lib "github.com/threeport/threeport/pkg/client/lib/v0"
	client "github.com/threeport/threeport/pkg/client/v0"
	util "github.com/threeport/threeport/pkg/util/v0"
)

const (
	ThreeportConfigName   = "config"
	ThreeportConfigType   = "yaml"
	ThreeportConfigEnvKey = "THREEPORT_CONFIG"
)

// ThreeportConfig is the client's configuration for connecting to Threeport instances
type ThreeportConfig struct {
	// All the threeport instances a user has available to use.
	ControlPlanes []ControlPlane

	// The name of the control plane currently in use.
	CurrentControlPlane string
}

// Control plane is an instance of Threeport control plane the client can use.
type ControlPlane struct {
	// The unique name of the threeport control plane.
	Name string

	// If true client certificate authentication is used.
	AuthEnabled bool

	// True used to indicate that the control plane was the first in the control plane group
	Genesis bool

	// The address for the threeport API.
	APIServer string

	// The threeport API's CA certificate.
	CACert string

	// Kubernetes API and connection info.
	KubeAPI KubeAPI

	// The infra provider hosting the threeport control plane.
	Provider string

	// The CIDR blocks allowed to reach the Kubernetes API of the cluster
	// hosting the threeport control plane, as given to tptctl up.  Kept so
	// that a reinstall records them again.
	K8sApiAllowedCidrs []string

	// Whether the Kubernetes API of the cluster hosting the threeport control
	// plane has no public IP endpoint, as given to tptctl up.  Kept so that a
	// reinstall records it again.
	PrivateK8sApi bool

	// The public addresses the outbound traffic of the cluster hosting the
	// threeport control plane comes from, recorded when tptctl up creates the
	// cluster.  Kept so that a reinstall records them again.
	EgressCidrs []string

	// Provider configuration for EKS-hosted threeport control planes.
	EKSProviderConfig EKSProviderConfig

	// Provider configuration for OKE-hosted threeport control planes.
	OKEProviderConfig OKEProviderConfig

	// Provider configuration for GKE-hosted threeport control planes.
	GKEProviderConfig GKEProviderConfig

	// InfraDestroyed is set once teardown has destroyed the infrastructure and
	// every provider-specific step after it, with only cleanup left that needs
	// neither the cluster nor the API. The control plane stays in the config
	// until that cleanup is done, and the next teardown skips straight to it.
	InfraDestroyed bool

	// GCP service accounts, created for GcpProviders on this control plane, that
	// teardown still has to remove. Recorded before the control plane's database
	// is destroyed, since that is the only place the providers are listed.
	PendingGcpCleanup []PendingGcpCleanup

	// Client authentication credentials to threeport API.
	Credentials []Credential

	// The encryption key used to encrypt secrets.
	EncryptionKey string
}

// KubeAPI is the information and credentials needed to connect to the
// Kubernetes API hosting the threeport control plane.
type KubeAPI struct {
	APIEndpoint   string
	CACertificate string
	Certificate   string
	Key           string
	Token         string
}

// EKSProviderConfig is the set of provider config information needed to manage
// EKS clusters on AWs.
type EKSProviderConfig struct {
	AwsConfigProfile string `json:"AWSConfigProfile,omitempty"`
	AwsRegion        string `json:"AWSRegion,omitempty"`
	AwsAccountID     string `json:"AWSAccountID,omitempty"`
}

// OKEProviderConfig is the set of provider config information needed to manage
// OKE clusters on OCI.
type OKEProviderConfig struct {
	OciRegion          string
	OciConfigProfile   string
	OciCompartmentOcid string
}

// GKEProviderConfig is the set of provider config information needed to manage
// GKE clusters on GCP.
type GKEProviderConfig struct {
	GcpProjectId string
	GcpRegion    string

	// The GKE cluster this control plane runs on. Empty means threeport- plus the control plane name.
	ClusterName string

	// The bucket a production control plane's database is backed up to.
	BackupBucket string

	// PrivateApi keeps a private GKE endpoint on an infrastructure upgrade.
	PrivateApi *bool

	// AllowedCidrs are the networks allowed to reach that endpoint.
	AllowedCidrs []string

	// ServiceAccountCleanupPending is set when teardown destroyed the cluster
	// but could not remove the GCP service account created for it. The next
	// teardown retries that removal.
	ServiceAccountCleanupPending bool
}

// PendingGcpCleanup identifies a GcpProvider's GCP service account to remove.
type PendingGcpCleanup struct {
	// The GcpProvider name the service account was created for.
	Name string

	// The GCP project the service account is in.
	ProjectID string
}

// Credential is a client certificate and key pair for authenticating to a Threeport instance.
type Credential struct {
	Name       string
	ClientCert string
	ClientKey  string
	Token      string
}

// GetAllControlPlaneNames returns all control plane names in a threeport config.
func (cfg *ThreeportConfig) GetAllControlPlaneNames() []string {
	var allControlPlanes []string
	for _, controlPlane := range cfg.ControlPlanes {
		allControlPlanes = append(allControlPlanes, controlPlane.Name)
	}

	return allControlPlanes
}

// CheckThreeportControlPlaneExists checks if a Threeport control plane within a config already contains
// control plane information
func (cfg *ThreeportConfig) CheckThreeportConfigEmpty() bool {
	return len(cfg.ControlPlanes) == 0
}

// CheckThreeportControlPlaneExists checks if a Threeport control plane within a config exists.
func (cfg *ThreeportConfig) CheckThreeportControlPlaneExists(createThreeportControlPlaneName string) bool {
	_, err := cfg.GetControlPlaneConfig(createThreeportControlPlaneName)
	return err == nil
}

// ValidateControlPlaneName returns an error when name is absent from the
// threeport config.
func (cfg *ThreeportConfig) ValidateControlPlaneName(name string) error {
	// return nil when a control plane has this name
	if cfg.CheckThreeportControlPlaneExists(name) {
		return nil
	}

	// return the error for an empty config
	if cfg.CheckThreeportConfigEmpty() {
		return fmt.Errorf(
			"control plane %q not found: the threeport config holds no control planes at all",
			name,
		)
	}

	// list the control plane names the config does hold
	return fmt.Errorf(
		"control plane %q not found in the threeport config, which names the control plane rather than the cluster hosting it; available control planes: %s",
		name,
		strings.Join(cfg.GetAllControlPlaneNames(), ", "),
	)
}

// GetThreeportAPIEndpoint returns the threeport API endpoint from threeport
// config.
func (cfg *ThreeportConfig) GetThreeportAPIEndpoint(requestedControlPlane string) (string, error) {
	controlPlane, err := cfg.GetControlPlaneConfig(requestedControlPlane)
	if err != nil {
		return "", errors.New("current control plane not found when retrieving threeport API endpoint")
	}
	return controlPlane.APIServer, nil
}

// GetThreeportAuthEnabled returns a boolean that indicates whether current
// control plane has auth enabled.
func (cfg *ThreeportConfig) GetThreeportAuthEnabled(requestedControlPlane string) (bool, error) {
	controlPlane, err := cfg.GetControlPlaneConfig(requestedControlPlane)
	if err != nil {
		return false, errors.New("current control plane not found when determining if threeport auth is enabled")
	}

	return controlPlane.AuthEnabled, nil
}

// GetThreeportEncryptionKey returns the encryption key that is used encrypt
// sensitive values in the Threeport database.
func (cfg *ThreeportConfig) GetThreeportEncryptionKey(requestedControlPlane string) (string, error) {
	controlPlane, err := cfg.GetControlPlaneConfig(requestedControlPlane)
	if err != nil {
		return "", errors.New("current control plane not found when retrieving threeport encryption key")
	}

	return controlPlane.EncryptionKey, nil
}

// GetThreeportInfraProvider returns the infra provider from
// the threeport config.
func (cfg *ThreeportConfig) GetThreeportInfraProvider(requestedControlPlane string) (string, error) {
	controlPlane, err := cfg.GetControlPlaneConfig(requestedControlPlane)
	if err != nil {
		return "", errors.New("current control plane not found when retrieving threeport infra provider")
	}
	return controlPlane.Provider, nil
}

// CheckThreeportGenesisControlPlane returns a boolean that indicates whether current
// control plane is the genesis control plane.
func (cfg *ThreeportConfig) CheckThreeportGenesisControlPlane(requestedControlPlane string) (bool, error) {
	controlPlane, err := cfg.GetControlPlaneConfig(requestedControlPlane)
	if err != nil {
		return false, errors.New("current control plane not found when checking for genesis info")
	}
	return controlPlane.Genesis, nil
}

// GetThreeportCertificatesForControlPlane returns the CA certificate, client
// certificate, and client private key for a named threeport control plane.
func (cfg *ThreeportConfig) GetThreeportCertificatesForControlPlane(requestedControlPlane string) (string, string, string, error) {
	controlPlane, err := cfg.GetControlPlaneConfig(requestedControlPlane)
	if err != nil {
		return "", "", "", errors.New("current control plane not found when retrieving threeport certificates")
	}

	// fetch certs from instance config
	caCert, err := util.Base64Decode(controlPlane.CACert)
	if err != nil {
		return "", "", "", fmt.Errorf("failed to decode CA certificate: %w", err)
	}
	var clientCert string
	var clientPrivateKey string
	credsFound := false
	for _, credential := range controlPlane.Credentials {
		if credential.Name == requestedControlPlane {
			cert, err := util.Base64Decode(credential.ClientCert)
			if err != nil {
				return "", "", "", fmt.Errorf("failed to decode client certificate: %w", err)
			}
			key, err := util.Base64Decode(credential.ClientKey)
			if err != nil {
				return "", "", "", fmt.Errorf("failed to decode client private key: %w", err)
			}
			clientCert = cert
			clientPrivateKey = key
			credsFound = true
			break
		}
	}
	if !credsFound {
		// for clusters with auth disabled return empty values
		return "", "", "", nil
	}

	return caCert, clientCert, clientPrivateKey, nil
}

// SetCurrentControlPlane updates the threeport config to set CurrentControlPlane as the
// provided control plane name.
func (cfg *ThreeportConfig) SetCurrentControlPlane(controlPlaneName string) {
	viper.Set("CurrentControlPlane", controlPlaneName)
	viper.WriteConfig()
}

// GetThreeportHTTPClient returns an HTTP client for a named threeport instance.
func (cfg *ThreeportConfig) GetHTTPClient(requestedControlPlane string) (*http.Client, error) {
	authEnabled, err := cfg.GetThreeportAuthEnabled(requestedControlPlane)
	if err != nil {
		return nil, fmt.Errorf("failed to get auth enabled: %w", err)
	}

	ca, clientCertificate, clientPrivateKey, err := cfg.GetThreeportCertificatesForControlPlane(requestedControlPlane)
	if err != nil {
		return nil, fmt.Errorf("failed to get threeport certificates: %w", err)
	}

	apiClient, err := client_lib.GetHTTPClient(authEnabled, ca, clientCertificate, clientPrivateKey, "")
	if err != nil {
		return nil, fmt.Errorf("failed to get http client: %w", err)
	}

	return apiClient, nil
}

// GetControlPlaneInstance returns the current control plane instance.
func (cfg *ThreeportConfig) GetControlPlaneInstance(requestedControlPlane string) (*v0.ControlPlaneInstance, error) {

	// get threeport API endpoint
	apiEndpoint, err := cfg.GetThreeportAPIEndpoint(requestedControlPlane)
	if err != nil {
		return nil, fmt.Errorf("failed to get threeport API endpoint from config: %w", err)
	}

	// get threeport API client
	apiClient, err := cfg.GetHTTPClient(requestedControlPlane)
	if err != nil {
		return nil, fmt.Errorf("failed to get threeport API client: %w", err)
	}

	for _, controlPlane := range cfg.ControlPlanes {
		if controlPlane.Name == requestedControlPlane {
			if controlPlaneInstance, err := client.GetControlPlaneInstanceByName(apiClient, apiEndpoint, controlPlane.Name); err != nil {
				return nil, fmt.Errorf("failed to retrieve current control plane instance: %w", err)
			} else {
				return controlPlaneInstance, nil
			}
		}
	}
	return nil, fmt.Errorf("failed to retrieve current control plane instance")
}

// errControlPlaneConfigNotFound is a name absent from the local config.
var errControlPlaneConfigNotFound = errors.New("not found")

// GetControlPlaneConfig returns the control plane config for name.
func (cfg *ThreeportConfig) GetControlPlaneConfig(name string) (*ControlPlane, error) {
	// return the entry whose name matches
	for _, controlPlane := range cfg.ControlPlanes {
		if controlPlane.Name == name {
			return &controlPlane, nil
		}
	}
	return nil, fmt.Errorf("control plane %s %w", name, errControlPlaneConfigNotFound)
}

// GetAwsConfigs returns AWS configs for the user and resource manager.
func (cfg *ThreeportConfig) GetAwsConfigs(requestedControlPlane string) (*aws.Config, *aws.Config, string, error) {
	controlPlane, err := cfg.GetControlPlaneConfig(requestedControlPlane)
	if err != nil {
		return nil, nil, "", fmt.Errorf("failed to get control plane config: %w", err)
	}
	awsConfigUser, err := tpaws.LoadAwsConfig(
		controlPlane.EKSProviderConfig.AwsConfigProfile,
		controlPlane.EKSProviderConfig.AwsRegion,
	)
	if err != nil {
		return nil, nil, "", fmt.Errorf("failed to load AWS configuration with local config: %w", err)
	}

	// test credentials for awsConfigUser
	var callerIdentity *sts.GetCallerIdentityOutput
	if callerIdentity, err = provider.GetCallerIdentity(awsConfigUser); err != nil {
		return nil, nil, "", fmt.Errorf("failed to get caller identity: %w", err)
	}
	fmt.Printf("Successfully authenticated to account %s as %s\n", *callerIdentity.Account, *callerIdentity.Arn)

	// assume role for AWS resource manager for infra teardown
	awsConfigResourceManager, err := tpaws.AssumeRole(
		*awsConfigUser,
		provider.GetResourceManagerRoleArn(
			controlPlane.Name,
			controlPlane.EKSProviderConfig.AwsAccountID,
		),
		controlPlane.EKSProviderConfig.AwsRegion,
	)
	if err != nil {
		return nil, nil, "", fmt.Errorf("failed to assume role for AWS resource manager: %w", err)
	}

	// test credentials for awsConfigResourceManager
	if callerIdentity, err = provider.GetCallerIdentity(awsConfigResourceManager); err != nil {
		return nil, nil, "", fmt.Errorf("failed to get caller identity: %w", err)
	}
	fmt.Printf("Successfully authenticated to account %s as %s\n", *callerIdentity.Account, *callerIdentity.Arn)

	return awsConfigUser, awsConfigResourceManager, *callerIdentity.Account, nil
}

// SetCurrentInstance updates the threeport config to set CurrentInstance as the
// provided instance name.
func (cfg *ThreeportConfig) SetCurrentInstance(instanceName string) {
	viper.Set("CurrentInstance", instanceName)
	viper.WriteConfig()
}

// DetermineThreeportConfigPath determines the path to the threeport config file.
// It accepts a path to a config file provided by the user (provided by flag) and
// if this value is received, it is returned.  If not, it checks the environment
// variable for a config file path.  If neither are provided, it returns the default
// path to the threeport config file.
// DetermineThreeportConfigPath determines the path to the threeport config file.
// It accepts a path to a config file provided by the user (provided by flag) and
// if this value is received, it is returned.  If not, it checks the environment
// variable for a config file path.  If neither are provided, it returns the default
// path to the threeport config file.
func DetermineThreeportConfigPath(cfgFile string) string {
	// return config file path if provided
	if cfgFile != "" {
		return cfgFile
	}

	// return config file path if provided in environment variable set
	envConfig, exists := os.LookupEnv(ThreeportConfigEnvKey)
	if exists {
		return envConfig
	}

	home, err := homedir.Dir()
	if err != nil {
		return ""
	}
	cfgFile = filepath.Join(
		DefaultThreeportConfigPath(home),
		fmt.Sprintf("%s.%s", ThreeportConfigName, ThreeportConfigType),
	)

	return cfgFile
}

// GetThreeportConfig retrieves the threeport config and name of the
// requested control plane.
func GetThreeportConfig(requestedControlPlane string) (*ThreeportConfig, string, error) {
	threeportConfig := &ThreeportConfig{}
	if err := viper.Unmarshal(threeportConfig); err != nil {
		return nil, "", fmt.Errorf("failed to unmarshal config: %w", err)
	}

	controlPlaneName := threeportConfig.CurrentControlPlane
	if requestedControlPlane != "" {
		controlPlaneName = requestedControlPlane
	}

	return threeportConfig, controlPlaneName, nil
}

// UpdateThreeportConfigInstance updates a threeport instance config
// and returns the updated threeport config.
func (c *ControlPlane) UpdateThreeportConfigInstance(f func(*ControlPlane)) (*ThreeportConfig, error) {

	// make requested changes to threeport instance config
	f(c)

	// pull latest threeport config from disk
	threeportConfig, _, err := GetThreeportConfig("")
	if err != nil {
		return nil, fmt.Errorf("failed to get threeport config: %w", err)
	}

	// sync threeport instance config changes to disk
	if err := UpdateThreeportConfig(threeportConfig, c); err != nil {
		return nil, fmt.Errorf("failed to update threeport config: %w", err)
	}

	return threeportConfig, nil
}

// UpdateThreeportConfig updates a threeport config to add or update a config
// for a threeport control plane and set it as the current control plane.
func UpdateThreeportConfig(
	threeportConfig *ThreeportConfig,
	threeportControlPlaneConfig *ControlPlane,
) error {
	if threeportConfig.CheckThreeportControlPlaneExists(threeportControlPlaneConfig.Name) {
		for n, instance := range threeportConfig.ControlPlanes {
			if instance.Name == threeportControlPlaneConfig.Name {
				threeportConfig.ControlPlanes[n] = *threeportControlPlaneConfig
			}
		}
	} else {
		threeportConfig.ControlPlanes = append(threeportConfig.ControlPlanes, *threeportControlPlaneConfig)
	}
	viper.Set("ControlPlanes", threeportConfig.ControlPlanes)
	viper.Set("CurrentControlPlane", threeportControlPlaneConfig.Name)
	if err := viper.WriteConfig(); err != nil {
		return fmt.Errorf("failed to write config to file: %w", err)
	}

	return nil
}

// replaceThreeportConfig writes entry over the control plane named fromName.
// The current control plane becomes entry's name.
func replaceThreeportConfig(threeportConfig *ThreeportConfig, fromName string, entry *ControlPlane) error {
	// write the new entry over the named one, and drop a stale copy of the new name
	replaced := false
	kept := make([]ControlPlane, 0, len(threeportConfig.ControlPlanes))
	for _, instance := range threeportConfig.ControlPlanes {
		if instance.Name == fromName {
			kept = append(kept, *entry)
			replaced = true
			continue
		}
		if instance.Name == entry.Name {
			continue
		}
		kept = append(kept, instance)
	}
	if !replaced {
		return fmt.Errorf("control plane %s not found", fromName)
	}

	// record the renamed entry as the current control plane
	threeportConfig.ControlPlanes = kept
	viper.Set("ControlPlanes", threeportConfig.ControlPlanes)
	viper.Set("CurrentControlPlane", entry.Name)
	if err := viper.WriteConfig(); err != nil {
		return fmt.Errorf("failed to write config to file: %w", err)
	}

	return nil
}

// DeleteThreeportConfigControlPlane updates a threeport config to remove a deleted
// threeport control plane and the current control plane.
func DeleteThreeportConfigControlPlane(threeportConfig *ThreeportConfig, deleteThreeportControlPlaneName string) {
	updatedControlPlanes := []ControlPlane{}
	for _, controlPlane := range threeportConfig.ControlPlanes {
		if controlPlane.Name == deleteThreeportControlPlaneName {
			continue
		} else {
			updatedControlPlanes = append(updatedControlPlanes, controlPlane)
		}
	}

	viper.Set("ControlPlanes", updatedControlPlanes)
	viper.Set("CurrentControlPlane", "")
	viper.WriteConfig()
}

// DefaultThreeportConfigPath returns the default directory for Threeport CLI
// data on the user's filesystem (config file, provider inventory, etc.).
func DefaultThreeportConfigPath(homedir string) string {
	return filepath.Join(homedir, ".threeport")
}

// DefaultProviderConfigDir returns the default path to the directory for storing
// infra provider inventory and config when not overridden (~/.threeport).
func DefaultProviderConfigDir() (string, error) {
	home, err := homedir.Dir()
	if err != nil {
		return "", fmt.Errorf("failed to determine user home directory: %w", err)
	}

	if err := os.MkdirAll(DefaultThreeportConfigPath(home), os.ModePerm); err != nil {
		return "", fmt.Errorf("failed to write create config directory: %w", err)
	}

	return DefaultThreeportConfigPath(home), nil
}

// DefaultPluginDir returns the default directory for tptctl plugin installation.
func DefaultPluginDir() (string, error) {
	home, err := homedir.Dir()
	if err != nil {
		return "", fmt.Errorf("failed to determine user home directory: %w", err)
	}

	return filepath.Join(home, ".threeport", "plugins"), nil
}

// InitConfig sets up the threeport config for a CLI.
func InitConfig(cmd *cobra.Command, cfgFile string) {
	cfgFile = DetermineThreeportConfigPath(cfgFile)

	// ensure config file exists (except for up command which creates it)
	if cmd != nil && cmd.Use != "up" {
		if _, err := os.Stat(cfgFile); errors.Is(err, os.ErrNotExist) {
			Error(fmt.Sprintf("config file %s does not exist", cfgFile), err)
			os.Exit(1)
		}
	}

	viper.SetConfigFile(cfgFile)

	if err := viper.ReadInConfig(); err != nil {
		Error("failed to read config", err)
		os.Exit(1)
	}
}

// LoadConfigIfPresent loads the threeport config for a command that has to run
// without one, such as tptctl version on a machine that has only just had
// tptctl installed.  It reports whether a config file was found.  Unlike
// InitConfig it never exits: a missing file is not an error, and a file that is
// there but cannot be read is returned as one.
func LoadConfigIfPresent(cfgFile string) (bool, error) {
	cfgFile = DetermineThreeportConfigPath(cfgFile)

	if _, err := os.Stat(cfgFile); err != nil {
		if errors.Is(err, os.ErrNotExist) {
			return false, nil
		}
		return false, fmt.Errorf("failed to check for config file %s: %w", cfgFile, err)
	}

	viper.SetConfigFile(cfgFile)
	if err := viper.ReadInConfig(); err != nil {
		return false, fmt.Errorf("failed to read config file %s: %w", cfgFile, err)
	}

	return true, nil
}
