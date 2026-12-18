package cmd

import (
	"errors"
	"fmt"
	"net/http"
	"os"
	"strings"

	"github.com/spf13/cobra"
	"k8s.io/apimachinery/pkg/apis/meta/v1/unstructured"

	"github.com/threeport/threeport/internal/version"
	api "github.com/threeport/threeport/pkg/api/v0"
	cli "github.com/threeport/threeport/pkg/cli/v0"
	client "github.com/threeport/threeport/pkg/client/v0"
	kube "github.com/threeport/threeport/pkg/kube/v0"
	installer "github.com/threeport/threeport/pkg/threeport-installer/v0"
	util "github.com/threeport/threeport/pkg/util/v0"
)

const controlPlaneControllerDeploy = "threeport-" + installer.ThreeportControlPlaneControllerName

var moduleUpgradeName string
var moduleUpgradeImageNamespace string
var moduleUpgradeImageTag string
var moduleNewControlPlaneName string
var moduleOldModuleName string
var moduleNewModuleName string
var moduleNewModuleNamespace string

// UpgradeModuleCmd updates a module through the control plane that owns it.
var UpgradeModuleCmd = &cobra.Command{
	Use:   "module",
	Short: "Update a module through its control plane",
	Long:  `Update a module through its control plane.`,
	Run: func(cmd *cobra.Command, args []string) {
		missingErr("upgrade module")
		os.Exit(1)
	},
}

// UpgradeModuleInPlaceCmd records a new image on the module.
var UpgradeModuleInPlaceCmd = &cobra.Command{
	Use:          "image",
	Short:        "Record a new image on the module",
	Long:         `Record a new image on the module.`,
	SilenceUsage: true,
	PreRun:       CommandPreRunFunc,
	Run:          runModuleImageUpgrade,
}

// UpgradeModuleBlueGreenCmd copies the control plane that runs the module.
var UpgradeModuleBlueGreenCmd = &cobra.Command{
	Use:          "blue-green",
	Short:        "Copy the control plane that runs the module",
	Long:         `Copy the control plane that runs the module.`,
	SilenceUsage: true,
	PreRun:       CommandPreRunFunc,
	Run:          runModuleBlueGreenUpgrade,
}

// runModuleImageUpgrade records the module image from the shared flags.
func runModuleImageUpgrade(cmd *cobra.Command, args []string) {
	// record the image the module runs
	apiClient, threeportConfig, apiEndpoint, requestedControlPlane := GetClientContext(cmd)
	encryptionKey, err := threeportConfig.GetThreeportEncryptionKey(requestedControlPlane)
	if err != nil {
		cli.Error("failed to get encryption key", err)
		os.Exit(1)
	}
	if err := cli.UpgradeModule(
		apiClient,
		apiEndpoint,
		encryptionKey,
		upgradeOldControlPlaneName,
		moduleUpgradeName,
		moduleUpgradeImageNamespace,
		moduleUpgradeImageTag,
		true,
	); err != nil {
		cli.Error("failed to upgrade module", err)
		os.Exit(1)
	}
	cli.Complete(fmt.Sprintf("module %s upgrade started", moduleUpgradeName))
}

// runModuleBlueGreenUpgrade requests a new child control plane that installs a
// new module in place of an old one. The old module keeps its record and keeps
// running until the new module's install succeeds, and its namespace is then
// deleted.
func runModuleBlueGreenUpgrade(cmd *cobra.Command, args []string) {
	apiClient, threeportConfig, apiEndpoint, requestedControlPlane := GetClientContext(cmd)
	encryptionKey, err := threeportConfig.GetThreeportEncryptionKey(requestedControlPlane)
	if err != nil {
		cli.Error("failed to get encryption key", err)
		os.Exit(1)
	}
	controlPlane, err := threeportConfig.GetControlPlaneConfig(requestedControlPlane)
	if err != nil {
		cli.Error("failed to get control plane config", err)
		os.Exit(1)
	}

	// only a child's controller runs the install of a module under a new name
	if err := requireModuleBlueGreenChild(upgradeOldControlPlaneName); err != nil {
		cli.Error("failed to upgrade module", err)
		os.Exit(1)
	}

	// resolve the control plane image from the one being replaced before anything is saved
	running, err := runningControlPlane(apiClient, apiEndpoint, upgradeOldControlPlaneName)
	if err != nil {
		cli.Error("failed to upgrade module", err)
		os.Exit(1)
	}
	imageNamespace, imageTag, err := moduleBlueGreenImage(upgradeImageNamespace, upgradeImageTag, running)
	if err != nil {
		cli.Error("failed to resolve control plane image", err)
		os.Exit(1)
	}

	// the new module, its namespace, and its image, from the old module's record
	moduleInstall, err := cli.ModuleReplaceRequestFor(apiClient, apiEndpoint, upgradeOldControlPlaneName, cli.ModuleReplacement{
		OldModuleName:      moduleOldModuleName,
		NewModuleName:      moduleNewModuleName,
		NewModuleNamespace: moduleNewModuleNamespace,
		ImageNamespace:     moduleUpgradeImageNamespace,
		ImageTag:           moduleUpgradeImageTag,
	})
	if err != nil {
		cli.Error("failed to upgrade module", err)
		os.Exit(1)
	}

	// check the upgrade before anything changes, and stop there for a dry run
	if err := cli.PreflightBlueGreen(apiClient, apiEndpoint, cli.BlueGreenPreflight{
		SourceName:           upgradeOldControlPlaneName,
		NewName:              moduleNewControlPlaneName,
		ImageNamespace:       imageNamespace,
		ImageTag:             imageTag,
		ModuleName:           moduleNewModuleName,
		ReplacedModuleName:   moduleOldModuleName,
		ModuleImageNamespace: moduleUpgradeImageNamespace,
		ModuleImageTag:       moduleUpgradeImageTag,
	}); err != nil {
		cli.Error("preflight failed", err)
		os.Exit(1)
	}
	if upgradeDryRun {
		cli.Complete("preflight passed, nothing changed")
		return
	}

	_, childTag, err := parentControlPlaneImage(apiClient, apiEndpoint, encryptionKey, true)
	if err != nil {
		cli.Error("failed to upgrade module", err)
		os.Exit(1)
	}
	if err := cli.UpgradeBlueGreen(
		threeportConfig,
		controlPlane,
		apiClient,
		apiEndpoint,
		encryptionKey,
		upgradeOldControlPlaneName,
		moduleNewControlPlaneName,
		childTag,
		imageNamespace,
		imageTag,
		moduleInstall,
	); err != nil {
		cli.Error("failed to upgrade module", err)
		os.Exit(1)
	}
	cli.Complete(fmt.Sprintf("module %s upgrade started in place of %s", moduleNewModuleName, moduleOldModuleName))
}

// requireModuleBlueGreenChild refuses a module blue-green of the connected
// control plane. The new module is installed by the install job the parent's
// controller runs for a child, and the connected control plane has none.
func requireModuleBlueGreenChild(oldControlPlaneName string) error {
	if oldControlPlaneName == "" {
		return fmt.Errorf(
			"--%s is required: a module blue-green replaces a child control plane, whose parent installs the new module",
			upgradeOldControlPlaneFlag,
		)
	}

	return nil
}

// runningControlPlane returns the control plane a module blue-green replaces: the
// named child, or the connected control plane when the name is empty.
func runningControlPlane(
	apiClient *http.Client,
	apiEndpoint string,
	name string,
) (*api.ControlPlaneInstance, error) {
	// the connected control plane is the one replaced when no child is named
	if name == "" {
		self, err := client.GetSelfControlPlaneInstance(apiClient, apiEndpoint)
		if err != nil {
			return nil, fmt.Errorf("failed to get control plane instance: %w", err)
		}
		return self, nil
	}

	child, err := client.GetControlPlaneInstanceByName(apiClient, apiEndpoint, name)
	if err != nil {
		return nil, fmt.Errorf("failed to get control plane %s: %w", name, err)
	}
	return child, nil
}

// moduleBlueGreenImage returns the image namespace and tag of the new control
// plane. A value from its flag wins. A flag left empty takes the value the
// replaced control plane runs, so a module upgrade leaves the control plane
// version alone unless the caller names one. A control plane that records no
// image leaves the value empty for the install's own default.
// Recorded component values that disagree return an error.
func moduleBlueGreenImage(
	flagNamespace string,
	flagTag string,
	running *api.ControlPlaneInstance,
) (string, string, error) {
	imageNamespace, imageTag := flagNamespace, flagTag
	if running == nil {
		return imageNamespace, imageTag, nil
	}
	if imageNamespace == "" {
		imageNamespace = util.DerefString(running.ImageNamespace)
	}
	if imageTag == "" {
		imageTag = util.DerefString(running.ImageTag)
	}
	if imageNamespace == "" {
		imageNamespace = recordedComponentValue(running.CustomComponentInfo, true)
	}
	if imageTag == "" {
		imageTag = recordedComponentValue(running.CustomComponentInfo, false)
	}

	// reject recorded values that do not share one namespace or one tag
	if imageNamespace == "" && componentFieldRecorded(running.CustomComponentInfo, true) {
		return "", "", errors.New("recorded component image namespaces differ: pass --control-plane-image-namespace")
	}
	if imageTag == "" && componentFieldRecorded(running.CustomComponentInfo, false) {
		return "", "", errors.New("recorded component image tags differ: pass --control-plane-image-tag")
	}

	return imageNamespace, imageTag, nil
}

// componentFieldRecorded reports whether any component records an image namespace or tag.
func componentFieldRecorded(components []*api.ControlPlaneComponent, namespace bool) bool {
	// report the first component that records this field
	for _, component := range components {
		if component == nil {
			continue
		}
		value := component.ImageTag
		if namespace {
			value = component.ImageNamespace
		}
		if value != "" {
			return true
		}
	}

	return false
}

// recordedComponentValue returns the image namespace or tag recorded on every
// component. An empty result means the components do not share one value.
func recordedComponentValue(components []*api.ControlPlaneComponent, namespace bool) string {
	// keep a value only when every recorded component agrees
	value := ""
	for _, component := range components {
		if component == nil {
			continue
		}
		next := component.ImageTag
		if namespace {
			next = component.ImageNamespace
		}
		if next == "" {
			continue
		}
		if value == "" {
			value = next
			continue
		}
		if value != next {
			return ""
		}
	}

	return value
}

// parentControlPlaneImage returns the image namespace and tag for the new control plane.
// An empty child name uses this tptctl build. A child name uses the parent's deployment.
func parentControlPlaneImage(
	apiClient *http.Client,
	apiEndpoint string,
	encryptionKey string,
	namedChild bool,
) (string, string, error) {
	// load the connected control plane for its namespace and image
	self, err := client.GetSelfControlPlaneInstance(apiClient, apiEndpoint)
	if err != nil {
		return "", "", fmt.Errorf("failed to get control plane instance: %w", err)
	}
	imageNamespace := util.DerefString(self.ImageNamespace)
	if !namedChild {
		return imageNamespace, version.GetVersion(), nil
	}

	// read the running control-plane-controller deployment on the parent
	tag := ""
	if self.KubernetesRuntimeInstanceID != nil {
		runtime, runtimeErr := client.GetKubernetesRuntimeInstanceByID(
			apiClient,
			apiEndpoint,
			*self.KubernetesRuntimeInstanceID,
		)
		if runtimeErr == nil {
			kubeClient, mapper, kubeErr := kube.GetClient(
				runtime,
				false,
				apiClient,
				apiEndpoint,
				encryptionKey,
			)
			if kubeErr == nil && mapper != nil {
				deploy, deployErr := kube.GetResource(
					"apps",
					"v1",
					"Deployment",
					util.DerefString(self.Namespace),
					controlPlaneControllerDeploy,
					kubeClient,
					*mapper,
				)
				if deployErr == nil {
					tag = deploymentImageTag(deploy)
				}
			}
		}
	}

	// use the parent control plane instance image tag when the deployment is missing
	if tag == "" {
		tag = util.DerefString(self.ImageTag)
	}
	return imageNamespace, tag, nil
}

// deploymentImageTag returns the tag of the first container image.
func deploymentImageTag(deploy *unstructured.Unstructured) string {
	// read the first container image
	containers, found, err := unstructured.NestedSlice(deploy.Object, "spec", "template", "spec", "containers")
	if err != nil || !found || len(containers) == 0 {
		return ""
	}
	container, ok := containers[0].(map[string]interface{})
	if !ok {
		return ""
	}
	image, _, _ := unstructured.NestedString(container, "image")
	if slash := strings.LastIndex(image, "/"); slash >= 0 {
		image = image[slash+1:]
	}
	colon := strings.LastIndex(image, ":")
	if colon < 0 || colon == len(image)-1 {
		return ""
	}
	return image[colon+1:]
}

// init registers the module upgrade commands and their flags.
func init() {
	// register the upgrade commands and their flags
	UpgradeCmd.AddCommand(UpgradeModuleCmd)
	UpgradeModuleCmd.AddCommand(UpgradeModuleInPlaceCmd)
	UpgradeModuleCmd.AddCommand(UpgradeModuleBlueGreenCmd)

	UpgradeModuleInPlaceCmd.Flags().StringVar(
		&moduleUpgradeName,
		"module-name", "", "Name of the module",
	)
	UpgradeModuleInPlaceCmd.MarkFlagRequired("module-name")
	UpgradeModuleCmd.PersistentFlags().StringVar(
		&moduleUpgradeImageNamespace,
		"module-image-namespace", "", "Image namespace of the module",
	)
	UpgradeModuleCmd.PersistentFlags().StringVar(
		&moduleUpgradeImageTag,
		"module-image-tag", "", "Image tag of the module",
	)
	UpgradeModuleCmd.PersistentFlags().StringVarP(
		&cliArgs.ControlPlaneName,
		"control-plane-name", "i", "", "Optional. Name of control plane. Will default to current control plane if not provided.",
	)
	UpgradeModuleCmd.PersistentFlags().StringVar(
		&upgradeOldControlPlaneName,
		upgradeOldControlPlaneFlag, "", upgradeOldControlPlaneHelp,
	)
	UpgradeModuleCmd.MarkPersistentFlagRequired("module-image-tag")
	UpgradeModuleBlueGreenCmd.Flags().StringVar(
		&moduleNewControlPlaneName,
		"new-control-plane-name", "", "Name of the new control plane",
	)
	UpgradeModuleBlueGreenCmd.MarkFlagRequired("new-control-plane-name")
	UpgradeModuleBlueGreenCmd.Flags().StringVar(
		&moduleOldModuleName,
		"old-module-name", "", "Name of the module this upgrade replaces. It keeps running until the new module is installed.",
	)
	UpgradeModuleBlueGreenCmd.MarkFlagRequired("old-module-name")
	UpgradeModuleBlueGreenCmd.Flags().StringVar(
		&moduleNewModuleName,
		"new-module-name", "", "Name of the module the new control plane installs",
	)
	UpgradeModuleBlueGreenCmd.MarkFlagRequired("new-module-name")
	UpgradeModuleBlueGreenCmd.Flags().StringVar(
		&moduleNewModuleNamespace,
		"new-module-namespace", "", "Optional. Kubernetes namespace of the new module. Empty derives it from --new-module-name.",
	)
	UpgradeModuleBlueGreenCmd.Flags().BoolVar(
		&upgradeDryRun,
		"dry-run", false, "Run the preflight checks and stop before anything changes.",
	)
	UpgradeModuleBlueGreenCmd.Flags().StringVar(
		&upgradeImageNamespace,
		"control-plane-image-namespace", "", "Image namespace of the new control plane. Empty keeps the namespace the replaced control plane runs.",
	)
	UpgradeModuleBlueGreenCmd.Flags().StringVar(
		&upgradeImageTag,
		"control-plane-image-tag", "", "Image tag of the new control plane. Empty keeps the tag the replaced control plane runs.",
	)
}
