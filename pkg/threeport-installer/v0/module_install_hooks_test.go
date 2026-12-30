package v0

import (
	"errors"
	"testing"

	"github.com/spf13/pflag"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
	"k8s.io/apimachinery/pkg/apis/meta/v1/unstructured"
)

// generatedStyleDeployment returns a manifest built the way the generated
// installer builds them: plain Go ints inside map[string]interface{}.
func generatedStyleDeployment() *unstructured.Unstructured {
	return &unstructured.Unstructured{Object: map[string]interface{}{
		"apiVersion": "apps/v1",
		"kind":       "Deployment",
		"metadata": map[string]interface{}{
			"name":      "threeport-widget-api-server",
			"namespace": "threeport-widget",
		},
		"spec": map[string]interface{}{
			"replicas": int64(1),
			"template": map[string]interface{}{
				"metadata": map[string]interface{}{"creationTimestamp": nil},
				"spec": map[string]interface{}{
					"containers": []interface{}{
						map[string]interface{}{
							"name": "api-server",
							"env": []interface{}{
								map[string]interface{}{"name": "MODULE_IMAGE_TAG", "value": "v1"},
							},
							"ports": []interface{}{
								map[string]interface{}{"containerPort": 1323, "name": "api"},
							},
							"readinessProbe": map[string]interface{}{"failureThreshold": 1},
						},
					},
				},
			},
		},
	}}
}

// envHooks is a module's hooks: it adds an environment variable to the API
// deployment and records what it was given.
type envHooks struct {
	ModuleInstallHooksBase
	seen []string
	ctx  *ModuleInstallContext
}

func (h *envHooks) Component(ctx *ModuleInstallContext, name string, obj *unstructured.Unstructured) error {
	h.ctx = ctx
	h.seen = append(h.seen, name+"/"+obj.GetKind())

	containers, found, err := unstructured.NestedSlice(obj.Object, "spec", "template", "spec", "containers")
	if err != nil || !found {
		return errors.New("no containers")
	}
	container := containers[0].(map[string]interface{})
	container["env"] = append(container["env"].([]interface{}), map[string]interface{}{
		"name": "GATEWAY_URL", "value": "https://gateway.example.com",
	})

	return unstructured.SetNestedSlice(obj.Object, containers, "spec", "template", "spec", "containers")
}

// TestAComponentHookCanAddAnEnvironmentVariable checks a hook can use the
// unstructured helpers on a manifest built the way the generated installer
// builds them.  Those helpers panic on the plain ints the manifests hold.
func TestAComponentHookCanAddAnEnvironmentVariable(t *testing.T) {
	deploy := generatedStyleDeployment()

	// without the conversion the helper a hook uses panics on the int
	assert.Panics(t, func() {
		_, _, _ = unstructured.NestedSlice(deploy.Object, "spec", "template", "spec", "containers")
	})

	hooks := &envHooks{}
	ctx := &ModuleInstallContext{ModuleNamespace: "threeport-widget", ControlPlaneNamespace: "threeport-control-plane"}
	require.NoError(t, ApplyComponentHook(hooks, ctx, "threeport-widget-api-server", deploy))

	assert.Equal(t, []string{"threeport-widget-api-server/Deployment"}, hooks.seen)
	assert.Same(t, ctx, hooks.ctx)

	containers, _, err := unstructured.NestedSlice(deploy.Object, "spec", "template", "spec", "containers")
	require.NoError(t, err)
	env := containers[0].(map[string]interface{})["env"].([]interface{})
	require.Len(t, env, 2)
	assert.Equal(t, "GATEWAY_URL", env[1].(map[string]interface{})["name"])

	// the rest of the manifest is unchanged
	assert.Equal(t, "threeport-widget-api-server", deploy.GetName())
	port := containers[0].(map[string]interface{})["ports"].([]interface{})[0].(map[string]interface{})["containerPort"]
	assert.Equal(t, int64(1323), port)
}

// TestAFailingComponentHookNamesTheComponent checks an error from a hook stops
// the install and says which component it was for.
func TestAFailingComponentHookNamesTheComponent(t *testing.T) {
	hooks := &failingHooks{}
	err := ApplyComponentHook(hooks, &ModuleInstallContext{}, "threeport-widget-api-server", generatedStyleDeployment())
	require.Error(t, err)
	assert.ErrorIs(t, err, errHookFailed)
	assert.Contains(t, err.Error(), "threeport-widget-api-server")
}

var errHookFailed = errors.New("hook failed")

type failingHooks struct{ ModuleInstallHooksBase }

func (failingHooks) Component(*ModuleInstallContext, string, *unstructured.Unstructured) error {
	return errHookFailed
}

// TestTheBaseHooksDoNothing checks a module that embeds the base, or has no
// hooks, gets no change to its install.
func TestTheBaseHooksDoNothing(t *testing.T) {
	var hooks ModuleInstallHooks = &ModuleInstallHooksBase{}
	ctx := &ModuleInstallContext{}

	assert.Nil(t, hooks.Config())
	hooks.Flags(pflag.NewFlagSet("test", pflag.ContinueOnError))
	assert.NoError(t, hooks.Validate(ctx))
	assert.NoError(t, hooks.PreInstall(ctx))
	assert.NoError(t, hooks.PostInstall(ctx))
	assert.NoError(t, hooks.PreUninstall(ctx))
	assert.NoError(t, hooks.PostUninstall(ctx))

	deploy := generatedStyleDeployment()
	require.NoError(t, ApplyComponentHook(hooks, ctx, "threeport-widget-api-server", deploy))
	assert.Equal(t, "threeport-widget-api-server", deploy.GetName())
	containers, _, err := unstructured.NestedSlice(deploy.Object, "spec", "template", "spec", "containers")
	require.NoError(t, err)
	assert.Len(t, containers[0].(map[string]interface{})["env"], 1)
}
