// Package hooks holds the install hooks of the generated test module.  The
// module's SDK config names NewInstallHooks, so compiling the module checks
// that the generated installer and the hooks interface still fit together.
package hooks

import (
	"fmt"

	"k8s.io/apimachinery/pkg/apis/meta/v1/unstructured"

	installer "github.com/threeport/threeport/pkg/threeport-installer/v0"
)

// testHooks embeds the base so it implements every hook, and overrides the one
// it uses.
type testHooks struct {
	installer.ModuleInstallHooksBase
}

// NewInstallHooks returns the test module's install hooks.
func NewInstallHooks() installer.ModuleInstallHooks {
	return &testHooks{}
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
