/*
Copyright © 2023 Threeport admin@threeport.io
*/
package cmd

import (
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"strings"

	"github.com/spf13/cobra"
	"github.com/spf13/viper"

	"github.com/threeport/threeport/internal/provider"
	v0 "github.com/threeport/threeport/pkg/api/v0"
	cli "github.com/threeport/threeport/pkg/cli/v0"
	threeport "github.com/threeport/threeport/pkg/threeport-installer/v0"
)

// upApis is the --apis value: comma-separated sdk-config API object group names, or none.
var upApis string

// UpCmd represents the create threeport command
var UpCmd = &cobra.Command{
	Use:     "up",
	Example: "tptctl up --name genesis",
	Short:   "Spin up a new deployment of the Threeport control plane",
	Long: `Spin up a new deployment of the Threeport control plane. A Threeport
control plane created with this command is called a 'genesis' control plane.  Subsequent
Threeport control planes can be created by the genesis control plane via the control plane API.
These are called 'derived' control planes.  These can also be referred to as 'parent' or 'child'
control planes if they are used to create or are created by another control plane.
`,
	SilenceUsage: true,
	PreRun: func(cmd *cobra.Command, args []string) {
		// if using eks provider, ensure aws-region is provided
		switch cliArgs.InfraProvider {
		case v0.KubernetesRuntimeInfraProviderEKS:
			cmd.MarkFlagRequired("aws-region")
		case v0.KubernetesRuntimeInfraProviderOKE:
			cmd.MarkFlagRequired("oci-region")
		}
	},
	Run: func(cmd *cobra.Command, args []string) {
		// set the config file path based on:
		// 1. the config file path provided with a flag by the user
		// 2. an environment variable
		// 3. the default config file path
		cfgFile := cli.DetermineThreeportConfigPath(cliArgs.CfgFile)
		// create a new threeport config file if it doesn't exist
		if _, err := os.Stat(cfgFile); errors.Is(err, os.ErrNotExist) {
			cfgDir := filepath.Dir(cfgFile)
			if err := os.MkdirAll(cfgDir, os.ModePerm); err != nil {
				cli.Error("failed to create directory for Threeport config file", err)
				os.Exit(1)
			}
			if err := viper.WriteConfigAs(cfgFile); err != nil {
				cli.Error("failed to write Threeport config file to disk", err)
				os.Exit(1)
			}
			// ensure config permissions are read/write for user only
			if err := os.Chmod(cfgFile, 0600); err != nil {
				cli.Error("failed to set permissions to read/write only", err)
				os.Exit(1)
			}
		}

		// set the config file path
		viper.SetConfigFile(cfgFile)

		// read the config file
		if err := viper.ReadInConfig(); err != nil {
			cli.Error("failed to read config", err)
			os.Exit(1)
		}

		// default --cluster-name to the threeport- prefixed runtime name
		// in control-plane-only mode when not supplied; this is the name
		// tptctl applies when it provisions the cluster itself (e.g. via
		// a prior --infra-only run)
		if cliArgs.ControlPlaneOnly && cliArgs.ClusterName == "" {
			cliArgs.ClusterName = provider.ThreeportRuntimeName(cliArgs.ControlPlaneName)
		}

		// default --tier when empty, the same on every provider
		cliArgs.Tier = cli.ResolveControlPlaneTier(cliArgs.InfraProvider, cliArgs.Tier)

		// flag validation
		if err := cli.ValidateCreateGenesisControlPlaneFlags(
			cliArgs.ControlPlaneName,
			cliArgs.InfraProvider,
			cliArgs.Tier,
			cliArgs.CreateRootDomain,
			cliArgs.AuthEnabled,
			cliArgs.KindPortMappings,
			cliArgs.ControlPlaneOnly,
			cliArgs.ClusterName,
			cliArgs.ApiPort,
		); err != nil {
			cli.Error("flag validation failed:", err)
			os.Exit(1)
		}
		if err := cli.ValidateGcpBackupRegionFlag(
			cliArgs.GcpBackupRegion,
			cliArgs.InfraProvider,
			cliArgs.Tier,
			cliArgs.ControlPlaneOnly,
		); err != nil {
			cli.Error("flag validation failed:", err)
			os.Exit(1)
		}
		if err := cli.ValidateStorageSizeFlags(
			cliArgs.MessageBrokerStorageSize,
			cliArgs.DatabaseStorageSize,
		); err != nil {
			cli.Error("flag validation failed:", err)
			os.Exit(1)
		}
		if err := cli.ValidateKubernetesVersionFlag(
			cliArgs.KubernetesVersion,
			cliArgs.InfraProvider,
			cliArgs.ControlPlaneOnly,
		); err != nil {
			cli.Error("flag validation failed:", err)
			os.Exit(1)
		}
		if err := cli.ValidateK8sApiAccessFlags(
			cliArgs.PrivateK8sApi,
			cliArgs.K8sApiAllowedCidrs,
			cliArgs.InfraProvider,
			cliArgs.ControlPlaneOnly,
		); err != nil {
			cli.Error("flag validation failed:", err)
			os.Exit(1)
		}

		cpi, err := cliArgs.CreateInstaller()
		if err != nil {
			cli.Error("failed to create threeport control plane installer", err)
			os.Exit(1)
		}

		// limit the install to the named API groups, or skip optional controllers
		switch {
		case upApis == "none":
			cli.Info("installing zero optional controllers")
			cpi.Opts.ControllerList = nil
		case upApis != "":
			selected, err := threeport.SelectControllersByGroup(
				threeport.ParseApis(upApis),
				cpi.Opts.ControllerList,
			)
			if err != nil {
				cli.Error("failed to select controllers", err)
				os.Exit(1)
			}
			selectedNames := make([]string, 0, len(selected))
			for _, controller := range selected {
				selectedNames = append(selectedNames, controller.Name)
			}
			cli.Info(fmt.Sprintf(
				"limiting install to %d controller(s): %s",
				len(selected), strings.Join(selectedNames, ", "),
			))
			cpi.Opts.ControllerList = selected
		}

		// record the group list on the self instance
		cpi.Opts.Apis = upApis

		err = cli.CreateGenesisControlPlane(cpi)
		if err != nil {
			cli.Error("failed to create threeport control plane", err)
			if errors.Is(err, cli.ErrThreeportConfigAlreadyExists) {
				cli.Info("if you wish to overwrite the existing config use --force-overwrite-config flag")
				cli.Warning("you will lose the ability to connect to the existing threeport control planes if they are still running")
			}
			os.Exit(1)
		}
	},
}

func init() {
	rootCmd.AddCommand(UpCmd)

	UpCmd.Flags().StringVarP(
		&cliArgs.ControlPlaneName,
		"name", "n", "", "Required. Name of genesis control plane.",
	)
	UpCmd.MarkFlagRequired("name")
	UpCmd.Flags().StringVarP(
		&cliArgs.InfraProvider,
		"provider", "p", "kind", fmt.Sprintf("The infrasture provider to install upon. Supported infra providers: %s", v0.SupportedInfraProviders()),
	)
	UpCmd.Flags().StringVar(
		&cliArgs.Tier,
		"tier", "", fmt.Sprintf(
			"Determines the level of availability and data retention for the control plane. One of: [%s, %s]. Defaults to %s on every provider. Pass --tier %s for a production control plane, which the kind provider cannot run.",
			threeport.ControlPlaneTierDev, threeport.ControlPlaneTierProd,
			threeport.DefaultControlPlaneTier,
			threeport.ControlPlaneTierProd,
		),
	)
	UpCmd.Flags().StringVar(
		&cliArgs.KubeconfigPath,
		"kind-kubeconfig", "", "Path to kubeconfig used for kind provider installs (default is $KUBECONFIG, then ~/.kube/config).",
	)
	UpCmd.Flags().StringVar(
		&cliArgs.AwsConfigProfile,
		"aws-config-profile", "default", "The AWS config profile to draw credentials from when using eks provider.",
	)
	UpCmd.Flags().BoolVar(
		&cliArgs.AwsConfigEnv,
		"aws-config-env", false, "Retrieve AWS credentials from environment variables when using eks provider.",
	)
	UpCmd.Flags().StringVar(
		&cliArgs.AwsRegion,
		"aws-region", "", "AWS region code to install threeport in when using eks provider. If provided, will take precedence over AWS config profile and environment variables.",
	)
	UpCmd.Flags().StringVar(
		&cliArgs.OciRegion,
		"oci-region", "", "OCI region code to install threeport in when using oke provider.",
	)
	UpCmd.Flags().StringVar(
		&cliArgs.OciConfigProfile,
		"oci-config-profile", "DEFAULT", "The OCI config profile to draw credentials from when using oke provider.",
	)
	UpCmd.Flags().StringVar(
		&cliArgs.GcpProjectId,
		"gcp-project-id", "", "Google Cloud project ID to install threeport in when using gke provider. If provided, will take precedence over environment variables.",
	)
	UpCmd.Flags().StringVar(
		&cliArgs.GcpRegion,
		"gcp-region", "", "Google Cloud region code to install threeport in when using gke provider. If provided, will take precedence over environment variables.",
	)
	UpCmd.Flags().StringVar(
		&cliArgs.GcpBackupRegion,
		"gcp-backup-region", "", "Google Cloud region of the bucket a production control plane on gke backs its database up to. Must differ from --gcp-region. Defaults to another region on the same continent.",
	)
	UpCmd.Flags().StringVar(
		&cliArgs.MessageBrokerStorageSize,
		"message-broker-storage-size", "", "Size of the volume each of the control plane's message broker servers stores its data on, such as 250Gi. Defaults to 5Gi on the development tier and 250Gi on production.",
	)
	UpCmd.Flags().StringVar(
		&cliArgs.DatabaseStorageSize,
		"database-storage-size", "", "Size of the volume each of the control plane's database nodes stores its data on, such as 1Ti. Defaults to 20Gi on the development tier and 1Ti on production.",
	)
	UpCmd.Flags().StringVar(
		&cliArgs.KubernetesVersion,
		"kubernetes-version", "", fmt.Sprintf(
			"Kubernetes minor version of the cluster tptctl creates on eks, gke or oke. One of %s. Defaults to %s.",
			strings.Join(v0.SupportedKubernetesVersions, ", "), v0.DefaultKubernetesVersion,
		),
	)
	UpCmd.Flags().StringVar(
		&cliArgs.NetworkCidrPool,
		"network-cidr-pool", "", "Comma-separated network blocks, each a /16 or larger, the control plane allocates its Kubernetes runtimes' network ranges from, a /16 each. Defaults to 10.16.0.0/16 through 10.255.0.0/16, except 10.96.0.0/16 and 10.244.0.0/16.",
	)
	UpCmd.Flags().StringVar(
		&cliArgs.NetworkCidr,
		"network-cidr", "", "Network range, a /16 or larger, of the control plane's own cluster on eks, gke or oke. Defaults to the first block of the pool. With --control-plane-only, records the existing cluster's range so no runtime is allocated it.",
	)
	UpCmd.Flags().BoolVar(
		&cliArgs.ForceOverwriteConfig,
		"force-overwrite-config", false, "Force the overwrite of an existing Threeport instance config.  Warning: this will erase the connection info for the existing instance.  Only do this if the existing instance has already been deleted and is no longer in use.",
	)
	UpCmd.Flags().BoolVar(
		&cliArgs.AuthEnabled,
		"auth-enabled", true, "Enable client certificate authentication. Can only be disabled when using kind provider.",
	)
	UpCmd.Flags().StringVar(
		&cliArgs.CreateRootDomain,
		"root-domain", "", "The root domain name to use for the Threeport API. Requires a public hosted zone in AWS Route53. A subdomain for the Threeport API will be added to the root domain.",
	)
	UpCmd.Flags().StringVar(
		&cliArgs.CreateAdminEmail,
		"admin-email", "", "Email address of control plane admin.  Provided to TLS provider.",
	)
	UpCmd.Flags().StringVarP(
		&cliArgs.ControlPlaneImageRepo,
		"control-plane-image-namespace", "r", "", "Alternate image namespace to pull threeport control plane images from.",
	)
	UpCmd.Flags().StringVarP(
		&cliArgs.ControlPlaneImageTag,
		"control-plane-image-tag", "t", "", "Alternate image tag for threeport control plane images.",
	)
	UpCmd.Flags().IntVar(
		&cliArgs.NumWorkerNodes,
		"num-worker-nodes", 0, "Number of additional worker nodes to deploy. Only applies to kind provider. (default is 0)",
	)
	UpCmd.Flags().BoolVar(
		&cliArgs.Debug,
		"debug", false, "Enable debug mode. Defaults to false.",
	)
	// Defaults to true. A failed install leaves whatever it got as far as
	// creating - a VPC, an IAM role, a cluster - running and billing, and the
	// operator has to know to go and remove it. Pass
	// --teardown-on-failure=false to keep the partial state for inspection.
	UpCmd.Flags().BoolVar(
		&cliArgs.TeardownOnFailure,
		"teardown-on-failure", true,
		"Tear down control plane resources if the install fails. Pass =false to leave partial state in place for debugging.",
	)
	UpCmd.Flags().DurationVar(
		&cliArgs.APIWaitTimeout,
		"api-wait-timeout", cli.DefaultAPIWaitTimeout,
		"How long to wait for the threeport API to answer once the control plane is installed. The API answers only after the database migrations have run, which is slow on a dev tier cluster.",
	)
	UpCmd.Flags().BoolVar(
		&cliArgs.ControlPlaneOnly,
		"control-plane-only", false, "Deploy the control plane on an existing runtime. Defaults to false.",
	)
	UpCmd.Flags().StringVar(
		&cliArgs.ClusterName,
		"cluster-name", "", "Optional. Name of the existing kubernetes cluster to install the control plane on. Only applicable with --control-plane-only.",
	)
	UpCmd.Flags().BoolVar(
		&cliArgs.InfraOnly,
		"infra-only", false, "Deploy only the infrastructure without the control plane. Defaults to false.",
	)
	UpCmd.Flags().BoolVar(
		&cliArgs.LocalRegistry,
		"local-registry", false, "Connects a local container registry to Threeport control plane cluster.  Only applicable with provider 'kind'.",
	)
	UpCmd.Flags().BoolVar(
		&cliArgs.PrivateK8sApi,
		"private-k8s-api", false, "Turn off the public IP endpoint of the control plane cluster's Kubernetes API.  tptctl and the control plane reach it through GKE's DNS endpoint, which Google authorizes by IAM, and the cluster's network and those connected to it reach its internal endpoint.  Defaults to false.  Only applicable with provider 'gke', and not with --control-plane-only.",
	)
	UpCmd.Flags().StringSliceVar(
		&cliArgs.K8sApiAllowedCidrs,
		"k8s-api-allowed-cidrs", []string{}, "Optional. Comma-separated IPv4 CIDR blocks allowed to reach the Kubernetes API of the control plane cluster, e.g. 203.0.113.7/32.  Include this machine's public address: tptctl needs the Kubernetes API to install the control plane, and fails before installing anything if it cannot reach it.  Defaults to empty, which leaves the Kubernetes API open to every address.  With --private-k8s-api, these are the private networks, such as a VPN, that may reach the internal endpoint, and this machine's address is not needed.  Not applicable with provider 'kind' or --control-plane-only.",
	)
	UpCmd.Flags().StringSliceVar(
		&cliArgs.KindPortMappings,
		"kind-port-mappings", []string{}, "Port mappings for kind provider. Format: <container-port>:<host-port>,<container-port>:<host-port>,...",
	)
	UpCmd.Flags().StringVar(
		&upApis,
		"apis", "", "Optional. Comma-separated list of sdk-config api object group names (e.g. kubernetes_workload,gateway) to limit the install to those apis' controllers. Use \"none\" to install zero optional controllers. Defaults to empty, which installs all controllers.",
	)
	UpCmd.Flags().IntVar(
		&cliArgs.ApiPort,
		"api-port", 0, fmt.Sprintf(
			"Host port to serve the Threeport API on.  Only applicable with provider 'kind'.  Defaults to %d with auth enabled and %d without.  Ports below 1024 need a host that permits binding them.",
			threeport.DefaultLocalAPIPortAuthEnabled,
			threeport.DefaultLocalAPIPortAuthDisabled,
		),
	)
	UpCmd.Flags().StringVar(
		&cliArgs.Namespace,
		"namespace", "", "Namespace to install the control plane into. Defaults to threeport-control-plane.",
	)
	UpCmd.Flags().StringVar(
		&cliArgs.FromNamespace,
		"from-namespace", "", "Namespace to copy the certificate authority and encryption key from. Only applicable with --control-plane-only, since the namespace has to exist in the cluster you install into.",
	)
	UpCmd.Flags().StringVar(
		&cliArgs.CACertFile,
		"ca-cert-file", "", "File holding the certificate authority certificate to install.",
	)
	UpCmd.Flags().StringVar(
		&cliArgs.CAKeyFile,
		"ca-key-file", "", "File holding the certificate authority private key to install.",
	)
	UpCmd.Flags().StringVar(
		&cliArgs.EncryptionKeyFile,
		"encryption-key-file", "", "File holding the encryption key to install.",
	)
}
