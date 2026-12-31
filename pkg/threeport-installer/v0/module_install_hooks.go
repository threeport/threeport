package v0

import (
	"encoding/json"
	"fmt"
	"net/http"

	"github.com/spf13/pflag"
	"k8s.io/apimachinery/pkg/api/meta"
	"k8s.io/apimachinery/pkg/apis/meta/v1/unstructured"
	utiljson "k8s.io/apimachinery/pkg/util/json"
	"k8s.io/client-go/dynamic"

	api "github.com/threeport/threeport/pkg/api/v0"
)

// ModuleInstallHooks adds module-specific steps to a generated module install
// and uninstall.  A module that needs extra steps embeds
// ModuleInstallHooksBase, overrides the methods it needs and names its
// constructor in the SDK config under Installer.Hooks.
//
// The interface is public API between Threeport and modules.  Methods are added
// to it, with no-op implementations in ModuleInstallHooksBase, and are not
// changed or removed without a major version.
type ModuleInstallHooks interface {
	// Config returns a pointer to the module's install config, a struct whose
	// fields hold the module's defaults and have json tags, which are the
	// field names in the install config file.  The install command fills it
	// from the module's defaults, then --install-config, then the module's
	// flags.  It returns the same pointer every time it is called, so the
	// flags and the installer see one config.  A module with no install config
	// returns nil, and its install command rejects --install-config.  When an
	// earlier version of the module had one, the installer removes the config
	// that version stored.
	Config() any

	// Flags adds module flags to the install command.  Each flag sets a field
	// of the struct Config returns.  A flag the user sets overrides the
	// install config file, and one they don't set leaves the file's value.
	Flags(flags *pflag.FlagSet)

	// Validate checks the install config, ctx.InstallConfig, before anything
	// in the cluster is changed.  An error stops the install.
	Validate(ctx *ModuleInstallContext) error

	// PreInstall runs after the module namespace exists and before the
	// module's components are deployed.
	PreInstall(ctx *ModuleInstallContext) error

	// Component can change a component's manifest before it is applied.  It is
	// called for the module API deployment, the module API service and each
	// controller deployment.  The name is the name of the Kubernetes object:
	// threeport-<module>-api-server for the API deployment and service, and
	// threeport-<module>-<controller>-controller for a controller.  Use the
	// object's kind to tell the API deployment from the API service.
	//
	// A hook adds to a manifest, for example environment variables, volumes and
	// annotations.  It must not change names, labels or selectors, because
	// control plane lifecycle code finds module deployments by them.
	Component(ctx *ModuleInstallContext, name string, obj *unstructured.Unstructured) error

	// PostInstall runs after the module API answers.
	PostInstall(ctx *ModuleInstallContext) error

	// PreUninstall runs before anything is removed, once none of the module's
	// objects exist, and can refuse the uninstall.  It runs again when an
	// uninstall that was refused or interrupted is run again.
	PreUninstall(ctx *ModuleInstallContext) error

	// PostUninstall runs after the module's namespace and registration are
	// removed.  An error leaves the uninstall unfinished, and it runs again when
	// the uninstall is run again.
	PostUninstall(ctx *ModuleInstallContext) error
}

// ModuleInstallContext gives a hook what the installer has.
type ModuleInstallContext struct {
	// KubeClient is the dynamic client for the control plane's cluster.
	KubeClient dynamic.Interface

	// KubeRestMapper is the REST mapper for the control plane's cluster.
	KubeRestMapper *meta.RESTMapper

	// ApiClient is the HTTP client for calls to the Threeport API.
	ApiClient *http.Client

	// ApiEndpoint is the Threeport API endpoint.
	ApiEndpoint string

	// ThreeportConfig is the loaded Threeport config, a *cli.ThreeportConfig
	// from github.com/threeport/threeport/pkg/cli/v0.  It is typed any because
	// that package imports this one.
	ThreeportConfig any

	// ControlPlaneName is the name of the control plane in the Threeport
	// config that the install is connected to.
	ControlPlaneName string

	// ControlPlaneNamespace is the Kubernetes namespace of the control plane
	// the module is installed in.
	ControlPlaneNamespace string

	// KubernetesRuntimeInstance is the Kubernetes runtime instance that hosts
	// the control plane.
	KubernetesRuntimeInstance *api.KubernetesRuntimeInstance

	// ModuleNamespace is the Kubernetes namespace of the module.
	ModuleNamespace string

	// AuthEnabled is true when auth is enabled on the Threeport API.
	AuthEnabled bool

	// ImageNamespace is the image namespace the module's images come from.
	ImageNamespace string

	// ImageTag is the image tag of the module's images.
	ImageTag string

	// InstallConfig is the module's install config, the value its Config hook
	// returned once filled in from the module's defaults, the install config
	// file and the module's flags.  In an uninstall it is filled in from the
	// config the last install stored.  It is nil when the module has no install
	// config.
	InstallConfig any
}

// ModuleInstallHooksBase implements every ModuleInstallHooks method as a
// no-op.  A module embeds it and overrides the methods it needs, so a method
// added to the interface later doesn't break the module.  The generated
// installer uses it when a module configures no hooks.
type ModuleInstallHooksBase struct{}

// Config returns nil: the module has no install config.
func (ModuleInstallHooksBase) Config() any { return nil }

// Flags adds no flags.
func (ModuleInstallHooksBase) Flags(*pflag.FlagSet) {}

// Validate accepts any config.
func (ModuleInstallHooksBase) Validate(*ModuleInstallContext) error { return nil }

// PreInstall does nothing.
func (ModuleInstallHooksBase) PreInstall(*ModuleInstallContext) error { return nil }

// Component leaves the manifest as it is.
func (ModuleInstallHooksBase) Component(*ModuleInstallContext, string, *unstructured.Unstructured) error {
	return nil
}

// PostInstall does nothing.
func (ModuleInstallHooksBase) PostInstall(*ModuleInstallContext) error { return nil }

// PreUninstall does nothing.
func (ModuleInstallHooksBase) PreUninstall(*ModuleInstallContext) error { return nil }

// PostUninstall does nothing.
func (ModuleInstallHooksBase) PostUninstall(*ModuleInstallContext) error { return nil }

// ApplyComponentHook calls the Component hook on a manifest the installer is
// about to apply.  The generated manifests hold plain Go ints, which the
// unstructured helpers a hook uses, such as NestedSlice, cannot copy.  So the
// manifest is converted to JSON types first.  The change a hook makes is made
// to obj, which the caller applies.
func ApplyComponentHook(
	hooks ModuleInstallHooks,
	ctx *ModuleInstallContext,
	name string,
	obj *unstructured.Unstructured,
) error {
	normalized, err := jsonTypes(obj.Object)
	if err != nil {
		return fmt.Errorf("failed to prepare %s manifest for the component hook: %w", name, err)
	}
	obj.Object = normalized

	if err := hooks.Component(ctx, name, obj); err != nil {
		return fmt.Errorf("component hook failed for %s: %w", name, err)
	}

	return nil
}

// jsonTypes returns a copy of an unstructured object's content with the types
// Kubernetes decoding gives: int64 for whole numbers and float64 otherwise.
func jsonTypes(content map[string]interface{}) (map[string]interface{}, error) {
	encoded, err := json.Marshal(content)
	if err != nil {
		return nil, fmt.Errorf("failed to encode manifest: %w", err)
	}
	var decoded map[string]interface{}
	if err := utiljson.Unmarshal(encoded, &decoded); err != nil {
		return nil, fmt.Errorf("failed to decode manifest: %w", err)
	}

	return decoded, nil
}
