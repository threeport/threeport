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
// attempt staged: the job mounts the Secret it is given, whatever it is named.
func TestModuleInstallJobMountsTheSecretItIsGiven(t *testing.T) {
	staged := ModuleInstallInputsSecretName("example", "primary-test", "attempt-1")

	pod, container := moduleInstallPod(t, "example", "abc", staged)

	require.Contains(t, container["args"], "--install-config")
	require.Contains(t, pod["volumes"], map[string]interface{}{
		"name":   "install-config",
		"secret": map[string]interface{}{"secretName": staged},
	})
}

// TestModuleInstallInputsSecretNamesAreUniquePerAttempt covers two installs of
// one module on one control plane: each attempt has its own Secret, whatever the
// image, a control plane in another namespace does too, and a long module name
// still fits.
func TestModuleInstallInputsSecretNamesAreUniquePerAttempt(t *testing.T) {
	one := ModuleInstallInputsSecretName("example", "primary-a", "attempt-1")
	require.Equal(t, one, ModuleInstallInputsSecretName("example", "primary-a", "attempt-1"), "the name is stable")
	require.NotEqual(t, one, ModuleInstallInputsSecretName("example", "primary-a", "attempt-2"))
	require.NotEqual(t, one, ModuleInstallInputsSecretName("example", "primary-b", "attempt-1"))

	// neither the stored config nor the job's credentials share its name
	require.NotEqual(t, ModuleInputsSecretName("example"), one)
	require.NotEqual(t, moduleInstallSecretName("example", "primary-a"), one)

	// a long module name and the default namespace stay within the limit
	long := ModuleInstallInputsSecretName(strings.Repeat("a", 60), "threeport-control-plane", "0123456789abcdef")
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

// TestModuleInstallJobPassesModuleInstallArgs covers the arguments the job passes
// to the plugin: they are the ones the generated plugin contract test parses, so
// the job cannot pass anything that test does not check.
func TestModuleInstallJobPassesModuleInstallArgs(t *testing.T) {
	imageNamespace := "registry.example"
	tag := "abc"
	module := &v0.ModuleApi{ImageNamespace: &imageNamespace, ImageTag: &tag}

	tests := []struct {
		name            string
		moduleNamespace string
		want            []string
	}{
		{
			name: "no module namespace",
			want: []string{
				"install",
				"--control-plane-image-namespace", "registry.example",
				"--control-plane-image-tag", "abc",
			},
		},
		{
			name:            "module namespace",
			moduleNamespace: "custom-ns",
			want: []string{
				"install",
				"--control-plane-image-namespace", "registry.example",
				"--control-plane-image-tag", "abc",
				"--module-namespace", "custom-ns",
			},
		},
	}
	for _, test := range tests {
		t.Run(test.name, func(t *testing.T) {
			require.Equal(t, test.want, ModuleInstallArgs(module, test.moduleNamespace))

			job := moduleInstallJob("primary-test", "example", module, test.moduleNamespace, 1, "")
			containers := job.Object["spec"].(map[string]interface{})["template"].(map[string]interface{})["spec"].(map[string]interface{})["containers"].([]interface{})
			got := containers[0].(map[string]interface{})["args"].([]interface{})
			want := make([]interface{}, 0, len(test.want))
			for _, arg := range test.want {
				want = append(want, arg)
			}
			require.Equal(t, want, got)
		})
	}
}

// TestModuleInstallJobWithAnInstallConfigAddsOnlyThatFlagToTheContract covers a
// module that has an install config: the job passes the arguments every plugin
// is built to accept, in the same order, and then --install-config with the path
// of the mounted file, so a plugin built before install configs is never given a
// flag it doesn't have.
func TestModuleInstallJobWithAnInstallConfigAddsOnlyThatFlagToTheContract(t *testing.T) {
	imageNamespace := "registry.example"
	tag := "abc"
	module := &v0.ModuleApi{ImageNamespace: &imageNamespace, ImageTag: &tag}

	for _, moduleNamespace := range []string{"", "custom-ns"} {
		job := moduleInstallJob("primary-test", "example", module, moduleNamespace, 1, "threeport-example-install-config")
		containers := job.Object["spec"].(map[string]interface{})["template"].(map[string]interface{})["spec"].(map[string]interface{})["containers"].([]interface{})
		got := containers[0].(map[string]interface{})["args"].([]interface{})

		want := []interface{}{}
		for _, arg := range ModuleInstallArgs(module, moduleNamespace) {
			want = append(want, arg)
		}
		want = append(want, "--install-config", "/etc/threeport/install-config/config.yaml")
		require.Equal(t, want, got, "module namespace %q", moduleNamespace)
	}
}
