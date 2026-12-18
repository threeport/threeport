package v0

import (
	"strings"
	"testing"

	"github.com/stretchr/testify/require"

	v0 "github.com/threeport/threeport/pkg/api/v0"
)

// moduleInstallPod returns the pod spec and the install container of a job.
func moduleInstallPod(t *testing.T, kebab, tag string, inputsSecret ...string) (map[string]interface{}, map[string]interface{}) {
	t.Helper()

	// build the job for a child in the primary-test namespace
	inputs := ""
	if len(inputsSecret) > 0 {
		inputs = inputsSecret[0]
	}
	imageNamespace := "registry.example"
	job := moduleInstallJob("primary-test", kebab, &v0.ModuleApi{
		ImageNamespace: &imageNamespace,
		ImageTag:       &tag,
	}, "", 1, inputs)
	spec, ok := job.Object["spec"].(map[string]interface{})
	require.True(t, ok)
	template, ok := spec["template"].(map[string]interface{})
	require.True(t, ok)
	pod, ok := template["spec"].(map[string]interface{})
	require.True(t, ok)
	containers, ok := pod["containers"].([]interface{})
	require.True(t, ok)
	container, ok := containers[0].(map[string]interface{})
	require.True(t, ok)

	return pod, container
}

// TestModuleInstallJobRunsAsTheParentControllerAccount covers the job that
// installs a module on a child: it runs as the account the parent control plane
// controller already uses to create cluster objects, so the install needs no
// binding of its own.
func TestModuleInstallJobRunsAsTheParentControllerAccount(t *testing.T) {
	// build the job and read its pod
	pod, container := moduleInstallPod(t, "example", "abc")

	// assert the pod runs as the control plane controller account
	require.Equal(t, ThreeportControlPlaneControllerName, pod["serviceAccountName"])

	// assert the container starts the module binary, which the plugin image has no entrypoint for
	require.Equal(t, []interface{}{"/example"}, container["command"])
	require.Equal(t, "/my_module", modulePluginCommand("my-module"))
	require.Equal(t, []interface{}{
		"install",
		"--control-plane-image-namespace",
		"registry.example",
		"--control-plane-image-tag",
		"abc",
	}, container["args"])

	// assert the container runs as root, so the plugin can write its config directory
	securityContext, ok := container["securityContext"].(map[string]interface{})
	require.True(t, ok)
	require.Equal(t, int64(0), securityContext["runAsUser"])
}

// TestModuleInstallJobWithoutAStoredInstallConfigIsUnchanged covers a module
// that has none: the job has the arguments and the one volume it had before
// install configs, so a plugin that predates them still runs.
func TestModuleInstallJobWithoutAStoredInstallConfigIsUnchanged(t *testing.T) {
	pod, container := moduleInstallPod(t, "example", "abc", "")

	require.Equal(t, []interface{}{
		"install",
		"--control-plane-image-namespace",
		"registry.example",
		"--control-plane-image-tag",
		"abc",
	}, container["args"])
	require.Len(t, pod["volumes"], 1)
	require.Len(t, container["volumeMounts"], 1)
}

// TestModuleInstallJobMountsAStoredInstallConfig covers a module with one: the
// job mounts the module's Secret and passes the file to the plugin, after the
// arguments it already had.
func TestModuleInstallJobMountsAStoredInstallConfig(t *testing.T) {
	pod, container := moduleInstallPod(t, "example", "abc", ModuleInputsSecretName("example"))

	require.Equal(t, []interface{}{
		"install",
		"--control-plane-image-namespace",
		"registry.example",
		"--control-plane-image-tag",
		"abc",
		"--install-config",
		"/etc/threeport/install-config/config.yaml",
	}, container["args"])
	require.Contains(t, container["volumeMounts"], map[string]interface{}{
		"name":      "install-config",
		"mountPath": "/etc/threeport/install-config",
		"readOnly":  true,
	})
	require.Contains(t, pod["volumes"], map[string]interface{}{
		"name":   "install-config",
		"secret": map[string]interface{}{"secretName": "threeport-example-install-config"},
	})

	// the job's own config still mounts where the CLI reads it
	require.Contains(t, container["volumeMounts"], map[string]interface{}{
		"name":      "config",
		"mountPath": moduleInstallConfigPath,
		"subPath":   moduleInstallConfigKey,
	})
}

// TestModuleInstallJobMountsTheSecretItIsGiven covers the install config one
// request carries: the job mounts the Secret it is given, whatever it is named.
func TestModuleInstallJobMountsTheSecretItIsGiven(t *testing.T) {
	staged := ModuleInstallInputsSecretName("example", "primary-test", "m.io/example-module-api registry.example abc")

	pod, container := moduleInstallPod(t, "example", "abc", staged)

	require.Contains(t, container["args"], "--install-config")
	require.Contains(t, pod["volumes"], map[string]interface{}{
		"name":   "install-config",
		"secret": map[string]interface{}{"secretName": staged},
	})
}

// TestModuleInstallInputsSecretNamesAreUniquePerRequest covers two installs of
// one module on one control plane: each request has its own Secret, a request
// for another namespace or image does too, and a long module name still fits.
func TestModuleInstallInputsSecretNamesAreUniquePerRequest(t *testing.T) {
	one := ModuleInstallInputsSecretName("example", "primary-a", "m.io/example-module-api reg one")
	require.Equal(t, one, ModuleInstallInputsSecretName("example", "primary-a", "m.io/example-module-api reg one"), "the name is stable")
	require.NotEqual(t, one, ModuleInstallInputsSecretName("example", "primary-a", "m.io/example-module-api reg two"))
	require.NotEqual(t, one, ModuleInstallInputsSecretName("example", "primary-b", "m.io/example-module-api reg one"))

	// neither the stored config nor the job's credentials share its name
	require.NotEqual(t, ModuleInputsSecretName("example"), one)
	require.NotEqual(t, moduleInstallSecretName("example", "primary-a"), one)

	// a long module name and the default namespace stay within the limit
	long := ModuleInstallInputsSecretName(strings.Repeat("a", 60), "threeport-control-plane", "m.io/x reg tag")
	require.LessOrEqual(t, len(long), moduleInstallNameLimit)
	require.Equal(t, len(moduleInstallSecretSuffix), len(moduleInstallInputsSuffix),
		"the name budget is the credentials secret's, so the two suffixes must be the same length")
}

// TestModuleInstallJobNamesAreUniquePerChild covers two control planes installing
// the same module: each gets its own job name, and a long name still fits.
func TestModuleInstallJobNamesAreUniquePerChild(t *testing.T) {
	// assert two namespaces do not share a job name
	require.NotEqual(t, moduleInstallJobName("example", "primary-a"), moduleInstallJobName("example", "primary-b"))
	require.NotEqual(t, moduleInstallSecretName("example", "primary-a"), moduleInstallSecretName("example", "primary-b"))

	// assert a long module name and the default namespace stay within the secret limit
	name := moduleInstallJobName(strings.Repeat("a", 26), "threeport-control-plane")
	require.LessOrEqual(t, len(moduleInstallSecretName(strings.Repeat("a", 26), "threeport-control-plane")), moduleInstallNameLimit)
	require.LessOrEqual(t, len(name), moduleInstallNameLimit)
}

// TestModuleInstallJobHasADeadline checks the install job fails on its own when
// it never finishes, which a pod that cannot pull its image would not.
func TestModuleInstallJobHasADeadline(t *testing.T) {
	// build the job and read its deadline
	namespace := "example"
	tag := "abc"
	job := moduleInstallJob("primary-test", "example-module", &v0.ModuleApi{
		ImageNamespace: &namespace,
		ImageTag:       &tag,
	}, "", 1, "")
	spec, ok := job.Object["spec"].(map[string]interface{})
	require.True(t, ok)

	// assert the deadline is set to the install limit
	require.Equal(t, moduleInstallDeadlineSeconds, spec["activeDeadlineSeconds"])
}
