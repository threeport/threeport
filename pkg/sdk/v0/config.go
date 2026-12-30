package v0

import (
	"fmt"
	"go/token"
	"os"
	"strings"

	yaml "sigs.k8s.io/yaml"

	"github.com/threeport/threeport/pkg/sdk/v0/util"
)

// SdkConfig contains all the configuration options available to a user
// of the SDK.
type SdkConfig struct {
	// The name of the module. This is used as a prefix for naming in many
	// places for modules.
	ModuleName string

	// ApiNamespace is the globally unique namespace for objects managed by this
	// API.  It prevents naming collisions between objects used in different
	// modules within a single Threeport control plane.  We recommend using a
	// domain name you own to make it globally unique.
	ApiNamespace string

	// The image namespace that will be used to store images for the module.
	// Image namespace consists of `registry/namespace`, e.g. `docker.io/threeport`.
	// A repository for each module will be created in this namespace.
	ImageNamespace string

	// Details to be displayed with the API swagger docs that are served by the
	// API server.
	ApiDocs ApiDocs

	// The configuration of API objects used in the module.
	ApiObjectConfig

	// Installer configures the module's generated installer.
	Installer InstallerConfig

	// The filepaths to files that should be excluded from code generation.
	ExcludeFiles []string
}

// InstallerConfig configures the generated module installer.
type InstallerConfig struct {
	// Hooks, if set, names the module's install hooks.  The generated
	// installer calls them at fixed points of the install.  Without it the
	// installer uses no-op hooks.
	Hooks *InstallHooks
}

// InstallHooks names the constructor of a module's install hooks.  The
// constructor has the signature
// `func() github.com/threeport/threeport/pkg/threeport-installer/v0.ModuleInstallHooks`
// and typically returns a type that embeds ModuleInstallHooksBase.  The package
// must not import the module's pkg/installer/v0, which imports it.
type InstallHooks struct {
	// PackagePath is the fully-qualified Go import path of the package
	// containing FuncName.
	PackagePath string

	// FuncName is the name of the exported constructor function.
	FuncName string
}

// ApiDocs contains the information displayed on the documentation page served
// by the API server.
type ApiDocs struct {
	// The title for the API documentation
	Title string

	// Description of the API.
	Description string

	// TosLink is a URL to the terms of service for the API.
	TosLink string

	// ContactName is the name of the primary contact for support.
	ContactName string

	// ContactUrl is a link to a support page online.
	ContactUrl string

	// ContactEmail is the email address to contact for support.
	ContactEmail string
}

// ApiObjectGroups contains the config for all API object groups.
type ApiObjectConfig struct {
	ApiObjectGroups []*ApiObjectGroup
}

// ApiObjectGroup is a collection of API objects and the attributes used
// for code generation.  When a group includes objects that are reconciled
// by a controller, it also represents a controller domain, i.e. a single controller
// manages reconciliation for all objects in an ApiObjectGroup.
type ApiObjectGroup struct {
	// Name of the api object group.
	Name *string

	// DockerfileTarget overrides the Dockerfile build target used for this
	// group's controller image. Empty means use the default `release` target.
	DockerfileTarget string

	// ControllerStartupHook, if set, causes the generated controller's main()
	// to call the given no-arg, error-returning function once at startup
	// (after logging is configured, before waiting for the API server to
	// become reachable). Lets a downstream module run custom initialization
	// (e.g. loading module-specific config) without hand-editing generated
	// code. A returned error is logged but does not stop the controller from
	// starting.
	ControllerStartupHook *ControllerStartupHook

	// List of api objects under the object group.
	Objects []*ApiObject
}

// ControllerStartupHook configures a function to call once at controller
// startup. See ApiObjectGroup.ControllerStartupHook.
type ControllerStartupHook struct {
	// PackagePath is the fully-qualified Go import path of the package
	// containing FuncName.
	PackagePath string

	// FuncName is the name of the function to call. It must have the
	// signature `func() error`.
	FuncName string

	// ErrorMessage is logged if the function returns an error.
	ErrorMessage string
}

// ApiObject contains the attributes needed to manage a threeport api object.
type ApiObject struct {
	// Name of the api object to manage with threeport.
	Name *string

	// Name of the api object to manage with threeport.
	Versions []*string

	// If false, acts as an override for API objects that have a "Definition" or
	// "Instance" suffix that do NOT want a connection established beteen them
	// for a DefinedInstance abstraction, e.g. KubernetesWorkloadResourceDefinition and
	// KubernetesWorkloadResourceInstance.  If this field is not included, the default
	// behavior is to create the DefinedInstance fields.
	//
	// If false on an API object with a "Definition" suffix:
	// * `threeport-sdk create` will not add a `Definition` field to the API
	//   object definition.
	// * `threeport-sdk create` will not add a slice of corresponding instances
	//   to the API object definition.
	// * `threeport-sdk gen` will not include a check in the API handler that
	//   deletes a definition to see if there are corresponding instances of the
	//   definition.
	//
	// If false on an API object with a "Instance" suffix:
	// * `threeport-sdk create` will not add an `Instance` field to the API
	//   object definition.
	// * `threeport-sdk create` will not add a foreign key reference back to the
	//   definition.
	// * `threeport-sdk gen` will not created the tptctl commands to manage
	// defined instance abstractions.
	DefinedInstance *bool

	// Indicates whether the object will need a controller
	// that is registered with the rest-api for reconciliation.
	Reconcilable *bool

	// Indicates whether the message will be persisted by NATS.  Set to true for
	// sensitive information, e.g. passwords or tokens.
	DisableNotificationPersistence *bool

	// Indicates whether the route should be exposed on the rest-api for the object
	// and whether the api model for this object needs to be generated.
	ExcludeRoute *bool

	// Indicates whether the object needs to be maintained in a database.
	ExcludeFromDb *bool

	// AllowCustomMiddleware indicates whether the api model for this object
	// needs custom middleware enabled.
	AllowCustomMiddleware *bool

	// LoadAssociationsFromDb indicates whether the response returned for an
	// object contains associated object data.
	LoadAssociationsFromDb *bool

	// Tptctl contains sdk configurations related to tptctl
	Tptctl *Tptctl

	// InternalOnly indicates whether the object is only used internally by the
	// controllers and should not be exposed to the user.
	InternalOnly *bool
}

// Tptctl contains attributes used by the SDK to generate tptctl
// command source code.
type Tptctl struct {
	Enabled    *bool
	ConfigPath *bool
}

// GetSdkConfig reads, unmarshalls and returns the SDK config from the specified
// path.
func GetSdkConfig(configPath string) (*SdkConfig, error) {
	configContent, err := os.ReadFile(configPath)
	if err != nil {
		return nil, fmt.Errorf("failed to read config file: %w", err)
	}

	var sdkConfig SdkConfig
	if err := yaml.UnmarshalStrict(configContent, &sdkConfig); err != nil {
		return nil, fmt.Errorf("failed to unmarshal config file yaml content: %w", err)
	}

	if err := ValidateSdkConfig(&sdkConfig); err != nil {
		return nil, fmt.Errorf("SDK config validation failed: %w", err)
	}

	return &sdkConfig, nil
}

// ValidateSdkConfig validates an SDK config.
func ValidateSdkConfig(sdkConfig *SdkConfig) error {
	// determine if repo is a module
	module, _, err := util.IsModule()
	if err != nil {
		return fmt.Errorf("failed to determine if generating code for a module: %w", err)
	}

	if module && sdkConfig.ApiNamespace == "" {
		return fmt.Errorf("ApiNamespace is a required field")
	}

	if err := validateInstallHooks(sdkConfig.Installer.Hooks); err != nil {
		return err
	}

	// check to make sure that defined instance objects have matching values for
	// the `DefinedInstance` field.  If they don't the API object definitions
	// will be incompatible.
	for _, objectGroup := range sdkConfig.ApiObjectConfig.ApiObjectGroups {
		for _, object := range objectGroup.Objects {
			definedInstance, definitionName, instanceName := IsOfDefinedInstance(
				*object.Name,
				objectGroup.Objects,
			)
			if !definedInstance {
				continue
			}
			switch {
			case strings.HasSuffix(*object.Name, "Definition"):
				for _, obj := range objectGroup.Objects {
					if *obj.Name == instanceName {
						if obj.DefinedInstance != nil && !*obj.DefinedInstance {
							return fmt.Errorf(
								"%s has 'DefinedInstance: false' but %s has 'DefinedInstance: true' (or is not set).  This will result in invalid API objects.  Both definition and instance must have the same value for 'DefinedInstance'",
								instanceName,
								*object.Name,
							)
						}
					}
				}
			case strings.HasSuffix(*object.Name, "Instance"):
				for _, obj := range objectGroup.Objects {
					if *obj.Name == definitionName {
						if obj.DefinedInstance != nil && !*obj.DefinedInstance {
							return fmt.Errorf(
								"%s has 'DefinedInstance: false' but %s has 'DefinedInstance: true' (or is not set).  This will result in invalid API objects.  Both definition and instance must have the same value for 'DefinedInstance'",
								definitionName,
								*object.Name,
							)
						}
					}
				}
			}
		}
	}

	return nil
}

// validateInstallHooks checks the install hooks config names a function the
// generated installer can call.
func validateInstallHooks(hooks *InstallHooks) error {
	if hooks == nil {
		return nil
	}
	if hooks.PackagePath == "" {
		return fmt.Errorf("Installer.Hooks.PackagePath is required when Installer.Hooks is set")
	}
	if hooks.FuncName == "" {
		return fmt.Errorf("Installer.Hooks.FuncName is required when Installer.Hooks is set")
	}
	if !token.IsExported(hooks.FuncName) || !token.IsIdentifier(hooks.FuncName) {
		return fmt.Errorf(
			"Installer.Hooks.FuncName %q must be an exported Go function name",
			hooks.FuncName,
		)
	}

	return nil
}

// IsOfDefinedInstance takes the name of any API object and the API object
// group it belongs to and returns whether it is a part of a DefinedInstance
// abstraction.  If it is, it returns the definition object name and the
// instance object name.
func IsOfDefinedInstance(
	objectName string,
	objGroupObjects []*ApiObject,
) (bool, string, string) {
	// check if SDK config declares is not of a DefinedInstance abstraction
	for _, obj := range objGroupObjects {
		if objectName == *obj.Name {
			if obj.DefinedInstance != nil && !*obj.DefinedInstance {
				return false, "", ""
			}
		}
	}

	switch {
	case strings.HasSuffix(objectName, "Definition"):
		// check for corresponding instance object
		rootObjectName := strings.TrimSuffix(objectName, "Definition")
		instanceName := fmt.Sprintf("%sInstance", rootObjectName)
		instanceFound := false
		for _, obj := range objGroupObjects {
			if *obj.Name == instanceName {
				instanceFound = true
				break
			}
		}
		if instanceFound {
			return true, objectName, instanceName
		}
	case strings.HasSuffix(objectName, "Instance"):
		// check for corresponding definition object
		rootObjectName := strings.TrimSuffix(objectName, "Instance")
		definitionName := fmt.Sprintf("%sDefinition", rootObjectName)
		definitionFound := false
		for _, obj := range objGroupObjects {
			if *obj.Name == definitionName {
				definitionFound = true
				break
			}
		}
		if definitionFound {
			return true, definitionName, objectName
		}
	}

	return false, "", ""
}

// ObjectFromGroup returns the SDK config's API object when given the object
// group and name of the object.
func ApiObjectFromGroup(
	objectName string,
	objectGroup *ApiObjectGroup,
) (*ApiObject, error) {
	var objectsFound []ApiObject
	for _, obj := range objectGroup.Objects {
		if *obj.Name == objectName {
			objectsFound = append(objectsFound, *obj)
		}
	}

	if len(objectsFound) > 1 {
		return nil, fmt.Errorf("multiple objects with name %s in object group", objectName)
	}

	if len(objectsFound) == 0 {
		return nil, fmt.Errorf("no objects with name %s found in object group", objectName)
	}

	return &objectsFound[0], nil
}
