// Package hooks holds the install hooks of the generated test module.  The
// module's SDK config names NewInstallHooks, so compiling the module checks
// that the generated installer and the hooks interface still fit together.
package hooks

import (
	"fmt"

	"github.com/spf13/pflag"
	"k8s.io/apimachinery/pkg/apis/meta/v1/unstructured"

	installer "github.com/threeport/threeport/pkg/threeport-installer/v0"
)

// InstallConfig is the test module's install config.  The field names in the
// install config file are the json tags.
type InstallConfig struct {
	// Region has a default.
	Region string `json:"region"`

	// Replicas has a default, and a flag.
	Replicas int `json:"replicas"`

	// Token has no default, and Validate requires it.
	Token string `json:"token"`
}

// testHooks embeds the base so it implements every hook, and overrides the ones
// it uses.
type testHooks struct {
	installer.ModuleInstallHooksBase
	config *InstallConfig
}

// NewInstallHooks returns the test module's install hooks, which hold the
// module's install config with its defaults.
func NewInstallHooks() installer.ModuleInstallHooks {
	return &testHooks{config: &InstallConfig{Region: "us-east-1", Replicas: 1}}
}

// Config returns the install config the install command fills.
func (h *testHooks) Config() any {
	return h.config
}

// Flags adds a flag for two of the install config's fields, bound to the config
// Config returns.
func (h *testHooks) Flags(flags *pflag.FlagSet) {
	flags.StringVar(&h.config.Region, "region", h.config.Region, "Region the module runs in.")
	flags.IntVar(&h.config.Replicas, "replicas", h.config.Replicas, "Replicas of the module API.")
}

// Validate requires a token.
func (h *testHooks) Validate(ctx *installer.ModuleInstallContext) error {
	config, ok := ctx.InstallConfig.(*InstallConfig)
	if !ok {
		return fmt.Errorf("the install config is a %T, not an *InstallConfig", ctx.InstallConfig)
	}
	if config.Token == "" {
		return fmt.Errorf("token is required: set it in the install config file")
	}

	return nil
}

// Component adds an environment variable to the module API deployment.
func (h *testHooks) Component(
	ctx *installer.ModuleInstallContext,
	name string,
	obj *unstructured.Unstructured,
) error {
	if obj.GetKind() != "Deployment" || name != "threeport-test-api-server" {
		return nil
	}

	containers, found, err := unstructured.NestedSlice(
		obj.Object, "spec", "template", "spec", "containers",
	)
	if err != nil || !found || len(containers) == 0 {
		return fmt.Errorf("failed to find the containers of %s: %v", name, err)
	}
	container := containers[0].(map[string]interface{})
	env, _ := container["env"].([]interface{})
	container["env"] = append(env, map[string]interface{}{
		"name":  "TEST_MODULE_INSTALL_HOOK",
		"value": ctx.ModuleNamespace,
	})

	return unstructured.SetNestedSlice(
		obj.Object, containers, "spec", "template", "spec", "containers",
	)
}
