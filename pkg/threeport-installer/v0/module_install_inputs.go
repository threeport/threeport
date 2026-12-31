package v0

import (
	"context"
	"fmt"
	"os"
	"reflect"

	"github.com/spf13/pflag"
	k8serrors "k8s.io/apimachinery/pkg/api/errors"
	"k8s.io/apimachinery/pkg/api/meta"
	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"
	"k8s.io/apimachinery/pkg/apis/meta/v1/unstructured"
	"k8s.io/apimachinery/pkg/runtime/schema"
	"k8s.io/client-go/dynamic"
	"sigs.k8s.io/yaml"

	kube "github.com/threeport/threeport/pkg/kube/v0"
	util "github.com/threeport/threeport/pkg/util/v0"
)

// The names here avoid "install config", which module_install.go already uses
// for the CLI config an install job mounts.  A module's inputs are its install
// config, and the code is named for what it holds: the module's inputs.

// ModuleInputsFlag is the install flag that names the module's install config
// file.
const ModuleInputsFlag = "install-config"

// ModuleInputsKey is the key the install config is stored under in its Secret.
const ModuleInputsKey = "config.yaml"

// moduleInputsLabel marks a Secret that holds a module's install config.  It is
// not moduleInstallLabel: cleanup after an install job removes every Secret
// with that one, and this Secret has to outlive the job.
const moduleInputsLabel = "threeport.io/module-install-config"

// ModuleInputsKebab returns the module name in kebab case, which names its
// install config Secret, from the module's API name, such as
// module.example.io/my-module-module-api.  It returns an empty string for a
// name that isn't a module API name.
func ModuleInputsKebab(moduleAPIName string) string {
	return moduleKebab(moduleAPIName)
}

// ModuleInputsSecretName returns the name of the Secret that holds a module's
// install config.  The module name is in kebab case.
func ModuleInputsSecretName(moduleKebab string) string {
	return fmt.Sprintf("threeport-%s-install-config", moduleKebab)
}

// recordingValue wraps a module flag's value.  Parsing the flag only records the
// string, and apply writes it to the wrapped value later.  The wrapped value
// has to see the user's strings once, after the install config file is read,
// because it can't be set again without changing what it means: a count flag
// adds one each time, and a list flag adds to a list that was already set.
type recordingValue struct {
	pflag.Value
	flag *pflag.Flag
	sets []string
}

// Set records the string.  pflag marks the flag as changed after it first sets
// it, so a flag that isn't changed yet starts a new record.  That drops a
// default the plugin contract test set to reset the flag, which the user didn't
// pass.
func (r *recordingValue) Set(s string) error {
	if !r.flag.Changed {
		r.sets = nil
	}
	r.sets = append(r.sets, s)

	return nil
}

// ModuleFlags is the set of flags a module's Flags hook added to the install
// command.  It holds what the user set them to until the install config file
// is read, and then writes it over the file's values: a flag overrides the file.
type ModuleFlags struct {
	values  []*recordingValue
	applied bool
}

// inheritedInstallFlags are the flags the install command gets from outside its
// own flag set, by name, with their shorthands: the persistent flags of the
// plugin's root command, and cobra's help flag.  They can't be looked up when the
// module's flags are added, because the root command declares its flags later:
// Go runs the init function of install_gen.go before that of root_gen.go.
var inheritedInstallFlags = map[string]string{
	"threeport-config":   "",
	"provider-config":    "",
	"control-plane-name": "i",
	"help":               "h",
}

// checkInheritedFlags returns an error when a module flag has the name or
// shorthand of a flag the install command inherits.  Cobra lets a command's own
// flag hide an inherited one of the same name, so the module would take the
// value meant for it: with --threeport-config, the install would connect to the
// control plane in the default config.  It panics on the same shorthand.
func checkInheritedFlags(flag *pflag.Flag) error {
	if _, ok := inheritedInstallFlags[flag.Name]; ok {
		return fmt.Errorf("module install flag --%s is already a flag of every plugin command", flag.Name)
	}
	for name, shorthand := range inheritedInstallFlags {
		if shorthand != "" && flag.Shorthand == shorthand {
			return fmt.Errorf(
				"module install flag --%s uses shorthand -%s, which is already --%s on every plugin command",
				flag.Name, shorthand, name,
			)
		}
	}

	return nil
}

// AddModuleFlags calls the module's Flags hook and adds the flags it defines to
// flags, the install command's flag set.  It returns an error when a module
// flag has the name or shorthand of a flag the install command already has or
// inherits.
func AddModuleFlags(hooks ModuleInstallHooks, flags *pflag.FlagSet) (*ModuleFlags, error) {
	// the hook writes to a scratch set so a clash is an error and not a panic
	// from pflag
	scratch := pflag.NewFlagSet("module", pflag.ContinueOnError)
	hooks.Flags(scratch)

	moduleFlags := &ModuleFlags{}
	var clash error
	scratch.VisitAll(func(flag *pflag.Flag) {
		if clash != nil {
			return
		}
		if clash = checkInheritedFlags(flag); clash != nil {
			return
		}
		if flags.Lookup(flag.Name) != nil {
			clash = fmt.Errorf("module install flag --%s is already an install command flag", flag.Name)

			return
		}
		if len(flag.Shorthand) == 1 && flags.ShorthandLookup(flag.Shorthand) != nil {
			clash = fmt.Errorf(
				"module install flag --%s uses shorthand -%s, which is already an install command flag",
				flag.Name, flag.Shorthand,
			)

			return
		}

		recorder := &recordingValue{Value: flag.Value, flag: flag}
		flag.Value = recorder
		moduleFlags.values = append(moduleFlags.values, recorder)
		flags.AddFlag(flag)
	})
	if clash != nil {
		return nil, clash
	}

	return moduleFlags, nil
}

// Changed reports whether the user set any module flag.
func (m *ModuleFlags) Changed() bool {
	if m == nil {
		return false
	}
	for _, value := range m.values {
		if value.flag.Changed {
			return true
		}
	}

	return false
}

// apply writes what the user set each module flag to into the install config,
// over what the file gave.  The flags only recorded their strings when they
// were parsed, so each wrapped value is set here for the first time, and a
// list flag replaces the file's list and a count flag counts from zero.  It
// does nothing the second time it is called.
func (m *ModuleFlags) apply() error {
	if m == nil || m.applied {
		return nil
	}
	m.applied = true

	for _, value := range m.values {
		if !value.flag.Changed {
			continue
		}

		// -vvv is three, whatever the file says.  A count flag adds one to
		// the value it has, which is the file's
		if value.Value.Type() == "count" {
			if err := value.Value.Set("0"); err != nil {
				return fmt.Errorf("failed to reset module install flag --%s: %w", value.flag.Name, err)
			}
		}
		for _, set := range value.sets {
			if err := value.Value.Set(set); err != nil {
				return fmt.Errorf("invalid value %q for module install flag --%s: %w", set, value.flag.Name, err)
			}
		}
	}

	return nil
}

// LoadModuleInstallInputs fills the module's install config and returns it.
// Values come from the module's defaults, which the Config hook's struct holds,
// then from the file at path if there is one, then from the module's flags.
// It returns nil when the module has no install config.
//
// A module with no install config rejects a file, except in the control plane's
// install job.  The job passes the config the module last installed with, which
// an earlier version of the module may have stored.  Rejecting it would fail the
// install that removes it, so the file is ignored.
//
// It doesn't call the Validate hook.  The installer does that before it
// changes anything in the cluster.
func LoadModuleInstallInputs(hooks ModuleInstallHooks, path string, flags *ModuleFlags) (any, error) {
	config := hooks.Config()
	if config == nil {
		if flags.Changed() {
			return nil, fmt.Errorf("module install flags were given, but this module has no install config")
		}
		if path != "" {
			if os.Getenv(ModuleInstallJobEnv) == "" {
				return nil, fmt.Errorf("--%s was given, but this module has no install config", ModuleInputsFlag)
			}
			fmt.Printf("Ignoring --%s: this version of the module has no install config\n", ModuleInputsFlag)
		}

		return nil, nil
	}
	value := reflect.ValueOf(config)
	if value.Kind() != reflect.Ptr || value.IsNil() || value.Elem().Kind() != reflect.Struct {
		return nil, fmt.Errorf(
			"the module's Config hook returned a %T, and it must return a non-nil pointer to a struct", config,
		)
	}

	if path != "" {
		contents, err := os.ReadFile(path)
		if err != nil {
			return nil, fmt.Errorf("failed to read install config file: %w", err)
		}
		// the field names are the struct's json tags.  A key the struct doesn't
		// have is most often a typo, so it is an error
		if err := yaml.UnmarshalStrict(contents, config); err != nil {
			return nil, fmt.Errorf("failed to read install config file %s: %w", path, err)
		}
	}

	// the flags are written last, so they override the file
	if err := flags.apply(); err != nil {
		return nil, err
	}

	return config, nil
}

// StoreModuleInstallInputs writes a module's install config to the Secret the
// control plane keeps it in, under ModuleInputsKey.  The namespace is the
// control plane's.  The module name is in kebab case.
func StoreModuleInstallInputs(
	kubeClient dynamic.Interface,
	mapper meta.RESTMapper,
	namespace string,
	moduleKebab string,
	config any,
) error {
	return writeInputsSecret(
		kubeClient, mapper, namespace, ModuleInputsSecretName(moduleKebab),
		map[string]interface{}{moduleInputsLabel: moduleKebab},
		config,
	)
}

// DeleteModuleInstallInputs removes a module's stored install config, which an
// earlier version of the module left when this one has none.  The config can hold
// secrets, and nothing reads it any more.  The namespace is the control plane's.
// The module name is in kebab case.  A Secret already gone is not an error.
func DeleteModuleInstallInputs(
	kubeClient dynamic.Interface,
	namespace string,
	moduleKebab string,
) error {
	return deleteModuleInstallConfig(kubeClient, namespace, ModuleInputsSecretName(moduleKebab))
}

// StageModuleInstallInputs writes the install config one install attempt carries
// to a Secret of its own, which the install job for that attempt's request
// mounts.  The ID is the one the request carries, from NewModuleInstallInputsID.
// It doesn't touch the module's stored install config: the install does that
// once it succeeds.
//
// The Secret has moduleInstallLabel, not moduleInputsLabel: the controller
// removes it when the request ends, and deleting a child removes it with the
// other install objects, and a blue-green upgrade doesn't copy it.
func StageModuleInstallInputs(
	kubeClient dynamic.Interface,
	mapper meta.RESTMapper,
	namespace string,
	moduleKebab string,
	inputsID string,
	config any,
) error {
	return writeInputsSecret(
		kubeClient, mapper, namespace, ModuleInstallInputsSecretName(moduleKebab, namespace, inputsID),
		map[string]interface{}{moduleInstallLabel: "true"},
		config,
	)
}

// DeleteStagedModuleInstallInputs removes the install config an attempt staged.
// A Secret already gone is not an error.
func DeleteStagedModuleInstallInputs(
	kubeClient dynamic.Interface,
	namespace string,
	moduleKebab string,
	inputsID string,
) error {
	return deleteModuleInstallConfig(kubeClient, namespace, ModuleInstallInputsSecretName(moduleKebab, namespace, inputsID))
}

// writeInputsSecret writes a module's install config to a Secret.
func writeInputsSecret(
	kubeClient dynamic.Interface,
	mapper meta.RESTMapper,
	namespace, name string,
	labels map[string]interface{},
	config any,
) error {
	contents, err := yaml.Marshal(config)
	if err != nil {
		return fmt.Errorf("failed to encode install config: %w", err)
	}

	secret := &unstructured.Unstructured{Object: map[string]interface{}{
		"apiVersion": "v1",
		"kind":       "Secret",
		"metadata": map[string]interface{}{
			"name":      name,
			"namespace": namespace,
			"labels":    labels,
		},
		"data": map[string]interface{}{
			ModuleInputsKey: util.Base64Encode(string(contents)),
		},
	}}
	if _, err := kube.CreateOrUpdateResource(secret, kubeClient, mapper); err != nil {
		return fmt.Errorf("failed to store install config: %w", err)
	}

	return nil
}

// CopyModuleInstallInputs copies every module's stored install config from one
// control plane namespace to another, labels included.  A blue-green upgrade
// calls it, because the namespace being replaced is removed, and with it the
// configs a later install or repair of a module starts from.  It copies
// nothing when the source has none.
func CopyModuleInstallInputs(
	kubeClient dynamic.Interface,
	mapper meta.RESTMapper,
	fromNamespace, toNamespace string,
) error {
	secrets, err := kubeClient.Resource(schema.GroupVersionResource{
		Version: "v1", Resource: "secrets",
	}).Namespace(fromNamespace).List(context.TODO(), metav1.ListOptions{LabelSelector: moduleInputsLabel})
	if err != nil {
		return fmt.Errorf("failed to list module install configs in %s: %w", fromNamespace, err)
	}
	for _, secret := range secrets.Items {
		if err := CopySecret(kubeClient, mapper, secret.GetName(), fromNamespace, toNamespace); err != nil {
			return fmt.Errorf("failed to copy module install config %s: %w", secret.GetName(), err)
		}
	}

	return nil
}

// loadStoredModuleInputs returns the install config a module was last installed
// with, or nil when the module has no install config.  A module whose install
// stored none gets its defaults.
//
// A field the struct no longer has is ignored.  The plugin may be newer than the
// install that stored the config, and an uninstall can't ask for the config to be
// corrected the way an install can.
func loadStoredModuleInputs(
	kubeClient dynamic.Interface,
	namespace, moduleKebab string,
	hooks ModuleInstallHooks,
) (any, error) {
	config := hooks.Config()
	if config == nil {
		return nil, nil
	}
	name := ModuleInputsSecretName(moduleKebab)
	secret, err := kubeClient.Resource(secretGVR).Namespace(namespace).Get(
		context.TODO(), name, metav1.GetOptions{},
	)
	if k8serrors.IsNotFound(err) {
		return config, nil
	}
	if err != nil {
		return nil, fmt.Errorf("failed to get module install config %s: %w", name, err)
	}
	encoded, _, err := unstructured.NestedString(secret.Object, "data", ModuleInputsKey)
	if err != nil {
		return nil, fmt.Errorf("failed to read module install config %s: %w", name, err)
	}
	contents, err := util.Base64Decode(encoded)
	if err != nil {
		return nil, fmt.Errorf("failed to decode module install config %s: %w", name, err)
	}
	if err := yaml.Unmarshal([]byte(contents), config); err != nil {
		return nil, fmt.Errorf("failed to read module install config %s: %w", name, err)
	}

	return config, nil
}
