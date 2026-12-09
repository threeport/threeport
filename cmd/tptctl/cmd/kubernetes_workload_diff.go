package cmd

import (
	"errors"
	"fmt"
	"os"

	cobra "github.com/spf13/cobra"
	cli "github.com/threeport/threeport/pkg/cli/v0"
	config_v0 "github.com/threeport/threeport/pkg/config/v0"
	yaml "sigs.k8s.io/yaml"
)

// GetKubernetesWorkloadDiffsCmd represents the command 'tptctl get kubernetes-workload-diffs'.
var GetKubernetesWorkloadDiffsCmd = &cobra.Command{
	Aliases: []string{"kubernetes-workload-diff", kubernetesWorkloadDiffShortAlias},
	Example: "  # get all workload diffs\n  tptctl get kubernetes-workload-diffs\n\n  # get a specific kubernetes workload diff\n  tptctl get kubernetes-workload-diff --name some-workload-diff",
	Long:    "Get workload diffs from the system. Use --name to get a specific kubernetes workload diff.",
	PreRun:  CommandPreRunFunc,
	Run: func(cmd *cobra.Command, args []string) {
		apiClient, _, apiEndpoint, requestedControlPlane := GetClientContext(cmd)

		// flag validation
		if err := cli.ValidateConfigNameFlags(
			k8sWorkloadConfigPath,
			k8sWorkloadName,
			"kubernetes workload diff",
		); err != nil {
			cli.Error("flag validation failed", err)
			os.Exit(1)
		}

		switch k8sWorkloadVersion {
		case "v0":
			// load values
			workloadDiffConfig := config_v0.KubernetesWorkloadDiffConfig{}
			if k8sWorkloadConfigPath != "" || k8sWorkloadStdin {
				configContent, err := cli.ReadConfigContent(k8sWorkloadConfigPath, k8sWorkloadStdin)
				if err != nil {
					cli.Error("failed to read config", err)
					os.Exit(1)
				}
				if err := yaml.UnmarshalStrict(configContent, &workloadDiffConfig); err != nil {
					cli.Error("failed to unmarshal config file yaml content", err)
					os.Exit(1)
				}
			} else if k8sWorkloadName != "" {
				workloadDiffConfig = config_v0.KubernetesWorkloadDiffConfig{
					KubernetesWorkloadDiff: config_v0.KubernetesWorkloadDiffValues{
						Name: &k8sWorkloadName,
					},
				}
			}

			// get kubernetes workload diffs
			workloadDiffs, err := workloadDiffConfig.Get(apiClient, apiEndpoint)
			if err != nil {
				cli.Error("failed to retrieve kubernetes workload diffs", err)
				os.Exit(1)
			}

			// check if kubernetes workload diff exists
			if len(*workloadDiffs) == 0 {
				cli.Info(fmt.Sprintf(
					"no kubernetes workload diffs found that are currently managed by %s threeport control plane",
					requestedControlPlane,
				))
				os.Exit(0)
			}

			// write the output
			switch k8sWorkloadOutput {
			case "tabular":
				if err := outputGetv0K8sWorkloadDiffsCmd(workloadDiffs); err != nil {
					cli.Error("failed to produce output", err)
					os.Exit(1)
				}
			case "yaml":
				if err := cli.YamlObjectOutput(*workloadDiffs); err != nil {
					cli.Error("failed to produce YAML output", err)
					os.Exit(1)
				}
			case "json":
				if err := cli.JsonObjectOutput(*workloadDiffs); err != nil {
					cli.Error("failed to produce JSON output", err)
					os.Exit(1)
				}
			default:
				cli.Error("", fmt.Errorf("unrecognized output format: %s", k8sWorkloadOutput))
				os.Exit(1)
			}
		default:
			cli.Error("", errors.New("unrecognized object version"))
			os.Exit(1)
		}
	},
	Short:        "Get workload diffs from the system",
	SilenceUsage: true,
	Use:          "kubernetes-workload-diffs",
}

// init registers the get command for a workload diff.
func init() {
	// register the command and its flags
	GetCmd.AddCommand(GetKubernetesWorkloadDiffsCmd)

	GetKubernetesWorkloadDiffsCmd.Flags().StringVarP(
		&k8sWorkloadName,
		"name", "n", "", "Name of kubernetes workload diff.",
	)
	GetKubernetesWorkloadDiffsCmd.Flags().StringVarP(
		&k8sWorkloadConfigPath,
		"config", "c", "", "Path to file with kubernetes workload diff config.",
	)
	GetKubernetesWorkloadDiffsCmd.Flags().StringVarP(
		&k8sWorkloadVersion,
		"version", "v", "v0", "Version of kubernetes workload diff objects to retrieve. One of: [v0]",
	)
	GetKubernetesWorkloadDiffsCmd.Flags().StringVarP(
		&k8sWorkloadOutput,
		"output", "o", "tabular", "Output format for kubernetes workload diff objects. One of: [tabular, yaml, json]",
	)
	GetKubernetesWorkloadDiffsCmd.Flags().StringVarP(
		&cliArgs.ControlPlaneName,
		"control-plane-name", "i", "", "Optional. Name of control plane. Will default to current control plane if not provided.",
	)
}

// CreateKubernetesWorkloadDiffCmd represents the command 'tptctl create kubernetes-workload-diff'.
var CreateKubernetesWorkloadDiffCmd = &cobra.Command{
	Aliases: []string{kubernetesWorkloadDiffShortAlias},
	Example: "  # create a new kubernetes workload diff using a config file\n  tptctl create kubernetes-workload-diff --config path/to/config.yaml",
	Long:    "Create a new kubernetes workload diff.",
	PreRun:  CommandPreRunFunc,
	Run: func(cmd *cobra.Command, args []string) {
		apiClient, _, apiEndpoint, _ := GetClientContext(cmd)

		// read kubernetes workload diff config
		configContent, err := cli.ReadConfigContent(k8sWorkloadConfigPath, k8sWorkloadStdin)
		if err != nil {
			cli.Error("failed to read config", err)
			os.Exit(1)
		}
		switch k8sWorkloadVersion {
		case "v0":
			var workloadDiffConfig config_v0.KubernetesWorkloadDiffConfig
			if err := yaml.UnmarshalStrict(configContent, &workloadDiffConfig); err != nil {
				cli.Error("failed to unmarshal config file yaml content", err)
				os.Exit(1)
			}

			// create kubernetes workload diff
			created, err := workloadDiffConfig.Create(apiClient, apiEndpoint)
			if err != nil {
				cli.Error("failed to create kubernetes workload diff", err)
				os.Exit(1)
			}

			cli.Complete(fmt.Sprintf("kubernetes workload diff %s created", *created.KubernetesWorkloadDiff.Name))
		default:
			cli.Error("", errors.New("unrecognized object version"))
			os.Exit(1)
		}
	},
	Short:        "Create a new kubernetes workload diff",
	SilenceUsage: true,
	Use:          "kubernetes-workload-diff",
}

// init registers the create command for a workload diff.
func init() {
	// register the command and its flags
	CreateCmd.AddCommand(CreateKubernetesWorkloadDiffCmd)

	CreateKubernetesWorkloadDiffCmd.Flags().StringVarP(
		&k8sWorkloadConfigPath,
		"config", "c", "", "Path to file with kubernetes workload diff config.",
	)
	CreateKubernetesWorkloadDiffCmd.Flags().BoolVar(
		&k8sWorkloadStdin,
		"stdin", false, "Read config from stdin instead of file.",
	)
	CreateKubernetesWorkloadDiffCmd.Flags().StringVarP(
		&cliArgs.ControlPlaneName,
		"control-plane-name", "i", "", "Optional. Name of control plane. Will default to current control plane if not provided.",
	)
	CreateKubernetesWorkloadDiffCmd.Flags().StringVarP(
		&k8sWorkloadVersion,
		"version", "v", "v0", "Version of workload diffs object to create. One of: [v0]",
	)
}

// ReplaceKubernetesWorkloadDiffCmd represents the command 'tptctl replace kubernetes-workload-diff'.
var ReplaceKubernetesWorkloadDiffCmd = &cobra.Command{
	Aliases: []string{kubernetesWorkloadDiffShortAlias},
	Example: "  # replace using a config file\n  tptctl replace kubernetes-workload-diff --config path/to/config.yaml --name some-workload-diff",
	Long:    "Replace an existing kubernetes workload diff. The request replaces the whole object. The config provides every field.",
	PreRun:  CommandPreRunFunc,
	Run: func(cmd *cobra.Command, args []string) {
		apiClient, _, apiEndpoint, _ := GetClientContext(cmd)

		switch k8sWorkloadVersion {
		case "v0":
			// load kubernetes workload diff config
			configContent, err := cli.ReadConfigContent(k8sWorkloadConfigPath, k8sWorkloadStdin)
			if err != nil {
				cli.Error("failed to read config", err)
				os.Exit(1)
			}
			var workloadDiffConfig config_v0.KubernetesWorkloadDiffConfig
			if err := yaml.UnmarshalStrict(configContent, &workloadDiffConfig); err != nil {
				cli.Error("failed to unmarshal config file yaml content", err)
				os.Exit(1)
			}

			// replace kubernetes workload diff
			updated, err := workloadDiffConfig.Replace(apiClient, apiEndpoint, k8sWorkloadName)
			if err != nil {
				cli.Error("failed to update kubernetes workload diff", err)
				os.Exit(1)
			}

			cli.Complete(fmt.Sprintf("kubernetes workload diff %s updated", *updated.KubernetesWorkloadDiff.Name))
		default:
			cli.Error("", errors.New("unrecognized object version"))
			os.Exit(1)
		}
	},
	Short:        "Replace an existing kubernetes workload diff",
	SilenceUsage: true,
	Use:          "kubernetes-workload-diff",
}

// init registers the replace command for a workload diff.
func init() {
	// register the command and its flags
	ReplaceCmd.AddCommand(ReplaceKubernetesWorkloadDiffCmd)

	ReplaceKubernetesWorkloadDiffCmd.Flags().StringVarP(
		&k8sWorkloadConfigPath,
		"config", "c", "", "Path to file with kubernetes workload diff config.  The config file must be a complete config, i.e. the provided config will be used to replace the entire existing config for the object with a PUT request.",
	)
	ReplaceKubernetesWorkloadDiffCmd.Flags().BoolVar(
		&k8sWorkloadStdin,
		"stdin", false, "Read config from stdin instead of file.",
	)
	ReplaceKubernetesWorkloadDiffCmd.Flags().StringVarP(
		&k8sWorkloadName,
		"name", "n", "", "Name of existing kubernetes workload diff to replace.  If the name in the kubernetes workload diff config is different from the name provided here, the name of the existing object will be updated with the name in the config.",
	)
	ReplaceKubernetesWorkloadDiffCmd.MarkFlagRequired("name")
	ReplaceKubernetesWorkloadDiffCmd.Flags().StringVarP(
		&cliArgs.ControlPlaneName,
		"control-plane-name", "i", "", "Optional. Name of control plane. Will default to current control plane if not provided.",
	)
	ReplaceKubernetesWorkloadDiffCmd.Flags().StringVarP(
		&k8sWorkloadVersion,
		"version", "v", "v0", "Version of workload diffs object to replace. One of: [v0]",
	)
}

// DeleteKubernetesWorkloadDiffCmd represents the command 'tptctl delete kubernetes-workload-diff'.
var DeleteKubernetesWorkloadDiffCmd = &cobra.Command{
	Aliases: []string{kubernetesWorkloadDiffShortAlias},
	Example: "  # delete using a config file\n  tptctl delete kubernetes-workload-diff --config path/to/config.yaml\n\n  # delete using name\n  tptctl delete kubernetes-workload-diff --name some-workload-diff",
	Long:    "Delete an existing kubernetes workload diff. Deleting the row removes nothing from the cluster.",
	PreRun:  CommandPreRunFunc,
	Run: func(cmd *cobra.Command, args []string) {
		apiClient, _, apiEndpoint, _ := GetClientContext(cmd)

		// flag validation
		if err := cli.ValidateConfigNameFlags(
			k8sWorkloadConfigPath,
			k8sWorkloadName,
			"kubernetes workload diff",
		); err != nil {
			cli.Error("flag validation failed", err)
			os.Exit(1)
		}

		switch k8sWorkloadVersion {
		case "v0":
			var workloadDiffConfig config_v0.KubernetesWorkloadDiffConfig
			if k8sWorkloadConfigPath != "" || k8sWorkloadStdin {
				// load kubernetes workload diff config
				configContent, err := cli.ReadConfigContent(k8sWorkloadConfigPath, k8sWorkloadStdin)
				if err != nil {
					cli.Error("failed to read config", err)
					os.Exit(1)
				}
				if err := yaml.UnmarshalStrict(configContent, &workloadDiffConfig); err != nil {
					cli.Error("failed to unmarshal config file yaml content", err)
					os.Exit(1)
				}
			} else {
				workloadDiffConfig = config_v0.KubernetesWorkloadDiffConfig{
					KubernetesWorkloadDiff: config_v0.KubernetesWorkloadDiffValues{
						Name: &k8sWorkloadName,
					},
				}
			}

			// delete kubernetes workload diff
			deleted, err := workloadDiffConfig.Delete(apiClient, apiEndpoint)
			if err != nil {
				cli.Error("failed to delete kubernetes workload diff", err)
				os.Exit(1)
			}

			cli.Complete(fmt.Sprintf("kubernetes workload diff %s deleted", *deleted.KubernetesWorkloadDiff.Name))
		default:
			cli.Error("", errors.New("unrecognized object version"))
			os.Exit(1)
		}
	},
	Short:        "Delete an existing kubernetes workload diff",
	SilenceUsage: true,
	Use:          "kubernetes-workload-diff",
}

// init registers the delete command for a workload diff.
func init() {
	// register the command and its flags
	DeleteCmd.AddCommand(DeleteKubernetesWorkloadDiffCmd)

	DeleteKubernetesWorkloadDiffCmd.Flags().StringVarP(
		&k8sWorkloadConfigPath,
		"config", "c", "", "Path to file with kubernetes workload diff config.",
	)
	DeleteKubernetesWorkloadDiffCmd.Flags().StringVarP(
		&k8sWorkloadName,
		"name", "n", "", "Name of kubernetes workload diff.",
	)
	DeleteKubernetesWorkloadDiffCmd.Flags().StringVarP(
		&cliArgs.ControlPlaneName,
		"control-plane-name", "i", "", "Optional. Name of control plane. Will default to current control plane if not provided.",
	)
	DeleteKubernetesWorkloadDiffCmd.Flags().StringVarP(
		&k8sWorkloadVersion,
		"version", "v", "v0", "Version of workload diffs object to delete. One of: [v0]",
	)
}
