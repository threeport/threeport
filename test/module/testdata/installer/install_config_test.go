package v0

import (
	"context"
	"fmt"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/spf13/pflag"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
	"k8s.io/apimachinery/pkg/api/meta"
	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"
	"k8s.io/apimachinery/pkg/apis/meta/v1/unstructured"
	"k8s.io/apimachinery/pkg/runtime"
	"k8s.io/apimachinery/pkg/runtime/schema"
	dynamicfake "k8s.io/client-go/dynamic/fake"
	"sigs.k8s.io/yaml"

	tp_installer "github.com/threeport/threeport/pkg/threeport-installer/v0"
	util "github.com/threeport/threeport/pkg/util/v0"

	"github.com/threeport/threeport-module-test/pkg/installer/v0/hooks"
)

// This file is tracked at test/module/testdata/installer and copied into the
// generated installer package before the module is built.  It runs the module's
// own hooks (test/module/testdata/install_hooks) through the generated
// installer, the way the generated install command does.

// loadInstallConfig fills the install config the way the generated install
// command does: the module's flags are parsed first, then the file is read, then
// the flags the user set are put back over it.
func loadInstallConfig(t *testing.T, moduleHooks tp_installer.ModuleInstallHooks, file string, args ...string) *hooks.InstallConfig {
	t.Helper()

	flags := pflag.NewFlagSet("install", pflag.ContinueOnError)
	moduleFlags, err := tp_installer.AddModuleFlags(moduleHooks, flags)
	require.NoError(t, err)
	require.NoError(t, flags.Parse(args))

	config, err := tp_installer.LoadModuleInstallInputs(moduleHooks, file, moduleFlags)
	require.NoError(t, err)

	return config.(*hooks.InstallConfig)
}

func writeInstallConfigFile(t *testing.T, contents string) string {
	t.Helper()

	path := filepath.Join(t.TempDir(), "install-config.yaml")
	require.NoError(t, os.WriteFile(path, []byte(contents), 0600))

	return path
}

// TestInstallConfigValuesComeFromTheFileAndFlagsOverrideThem covers the three
// sources of the module's inputs, in order: its defaults, the file, and the
// flags.
func TestInstallConfigValuesComeFromTheFileAndFlagsOverrideThem(t *testing.T) {
	file := writeInstallConfigFile(t, "region: eu-west-1\nreplicas: 3\ntoken: from-file\n")

	assert.Equal(t,
		&hooks.InstallConfig{Region: "us-east-1", Replicas: 1},
		loadInstallConfig(t, NewHooks(), ""),
		"with no file or flags, the module's defaults",
	)
	assert.Equal(t,
		&hooks.InstallConfig{Region: "eu-west-1", Replicas: 3, Token: "from-file"},
		loadInstallConfig(t, NewHooks(), file),
		"the file's values replace the defaults",
	)
	assert.Equal(t,
		&hooks.InstallConfig{Region: "eu-west-1", Replicas: 7, Token: "from-file"},
		loadInstallConfig(t, NewHooks(), file, "--replicas", "7"),
		"a flag overrides the file, and a flag that was not set leaves the file's value",
	)
	assert.Equal(t,
		&hooks.InstallConfig{Region: "us-east-1", Replicas: 3, Token: "from-file"},
		loadInstallConfig(t, NewHooks(), file, "--region", "us-east-1"),
		"a flag set to its default overrides the file too",
	)
}

// newFakeInstaller returns an installer over a fake cluster, with the install
// config the module's hooks were given.
func newFakeInstaller(t *testing.T, config *hooks.InstallConfig, objects ...runtime.Object) (*Installer, *dynamicfake.FakeDynamicClient) {
	t.Helper()

	kubeClient := dynamicfake.NewSimpleDynamicClient(runtime.NewScheme(), objects...)
	mapper := meta.NewDefaultRESTMapper([]schema.GroupVersion{
		{Version: "v1"},
		{Group: "apps", Version: "v1"},
		{Group: "policy", Version: "v1"},
		{Group: "networking.k8s.io", Version: "v1"},
	})
	for _, kind := range []struct {
		group, kind string
		scope       meta.RESTScope
	}{
		{"", "Namespace", meta.RESTScopeRoot},
		{"", "Secret", meta.RESTScopeNamespace},
		{"", "ConfigMap", meta.RESTScopeNamespace},
		{"", "Service", meta.RESTScopeNamespace},
		{"apps", "Deployment", meta.RESTScopeNamespace},
		{"policy", "PodDisruptionBudget", meta.RESTScopeNamespace},
		{"networking.k8s.io", "NetworkPolicy", meta.RESTScopeNamespace},
	} {
		mapper.Add(schema.GroupVersionKind{Group: kind.group, Version: "v1", Kind: kind.kind}, kind.scope)
	}
	var restMapper meta.RESTMapper = mapper

	installer := NewInstaller(kubeClient, &restMapper)
	if config != nil {
		installer.InstallConfig = config
	}

	return installer, kubeClient
}

// TestAFailedValidateLeavesTheClusterUnchanged covers a config the module's
// Validate refuses: the install fails, and nothing was written, not even the
// module's namespace.
func TestAFailedValidateLeavesTheClusterUnchanged(t *testing.T) {
	// no token, which Validate requires
	installer, kubeClient := newFakeInstaller(t, &hooks.InstallConfig{Region: "us-east-1", Replicas: 1})

	err := installer.InstallTestModule()

	require.Error(t, err)
	assert.Contains(t, err.Error(), "invalid install config")
	assert.Contains(t, err.Error(), "token is required")
	assert.Empty(t, kubeClient.Actions(), "a failed Validate must not touch the cluster")
}

// installAnswering returns the Threeport API the install talks to.  It answers
// every request with one control plane instance, which makes the install treat
// the default control plane namespace as the control plane's.
func installAnswering(t *testing.T) *httptest.Server {
	t.Helper()

	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Content-Type", "application/json")
		fmt.Fprint(w, `{"Data":[{"ID":1,"Name":"control-plane"}]}`)
	}))
	t.Cleanup(server.Close)

	return server
}

// controlPlaneObjects returns what an install reads from the control plane: its
// namespace, and the secrets it copies into the module's.
func controlPlaneObjects() []runtime.Object {
	secrets := []runtime.Object{&unstructured.Unstructured{Object: map[string]interface{}{
		"apiVersion": "v1",
		"kind":       "Namespace",
		"metadata":   map[string]interface{}{"name": defaultThreeportNamespace, "uid": "control-plane-uid"},
	}}}
	for _, name := range tp_installer.ModuleCopiedSecretNames() {
		secrets = append(secrets, &unstructured.Unstructured{Object: map[string]interface{}{
			"apiVersion": "v1",
			"kind":       "Secret",
			"metadata":   map[string]interface{}{"name": name, "namespace": defaultThreeportNamespace},
			"data":       map[string]interface{}{"key": util.Base64Encode("value")},
		}})
	}

	return secrets
}

// TestTheInstallConfigIsStoredAfterTheInstall covers a direct install of a
// module with an install config: the config the install used is in the
// threeport-test-install-config Secret in the control plane's namespace, under
// config.yaml.
func TestTheInstallConfigIsStoredAfterTheInstall(t *testing.T) {
	server := installAnswering(t)
	config := &hooks.InstallConfig{Region: "eu-west-1", Replicas: 3, Token: "s3cret"}
	installer, kubeClient := newFakeInstaller(t, config, controlPlaneObjects()...)
	installer.ApiClient = server.Client()
	installer.ApiEndpoint = strings.TrimPrefix(server.URL, "http://")

	require.NoError(t, installer.InstallTestModule())

	secret, err := kubeClient.Resource(schema.GroupVersionResource{Version: "v1", Resource: "secrets"}).
		Namespace(defaultThreeportNamespace).
		Get(context.TODO(), "threeport-test-install-config", metav1.GetOptions{})
	require.NoError(t, err)
	encoded, found, err := unstructured.NestedString(secret.Object, "data", "config.yaml")
	require.NoError(t, err)
	require.True(t, found)
	contents, err := util.Base64Decode(encoded)
	require.NoError(t, err)
	var stored hooks.InstallConfig
	require.NoError(t, yaml.Unmarshal([]byte(contents), &stored))
	assert.Equal(t, *config, stored)
}

// TestAModuleWithoutAnInstallConfigStoresNone covers the base hooks: no config
// to give the installer, so no Secret is written.
func TestAModuleWithoutAnInstallConfigStoresNone(t *testing.T) {
	server := installAnswering(t)
	installer, kubeClient := newFakeInstaller(t, nil, controlPlaneObjects()...)
	installer.ApiClient = server.Client()
	installer.ApiEndpoint = strings.TrimPrefix(server.URL, "http://")
	installer.Hooks = &tp_installer.ModuleInstallHooksBase{}

	require.NoError(t, installer.InstallTestModule())

	_, err := kubeClient.Resource(schema.GroupVersionResource{Version: "v1", Resource: "secrets"}).
		Namespace(defaultThreeportNamespace).
		Get(context.TODO(), "threeport-test-install-config", metav1.GetOptions{})
	require.Error(t, err)
}

// storedInstallConfig is the Secret an earlier version of the module left.
func storedInstallConfig() runtime.Object {
	return &unstructured.Unstructured{Object: map[string]interface{}{
		"apiVersion": "v1",
		"kind":       "Secret",
		"metadata": map[string]interface{}{
			"name":      "threeport-test-install-config",
			"namespace": defaultThreeportNamespace,
		},
		"data": map[string]interface{}{"config.yaml": util.Base64Encode("token: s3cret\n")},
	}}
}

// failingPostInstallHooks have no install config, and fail the install at its
// last hook.
type failingPostInstallHooks struct {
	tp_installer.ModuleInstallHooksBase
}

func (failingPostInstallHooks) PostInstall(*tp_installer.ModuleInstallContext) error {
	return fmt.Errorf("post-install refused")
}

// unvalidatedHooks declare an install config, and accept an installer that was
// not given it.
type unvalidatedHooks struct {
	tp_installer.ModuleInstallHooksBase
}

func (unvalidatedHooks) Config() any { return &hooks.InstallConfig{} }

// TestAStoredInstallConfigIsRemovedWhenTheModuleHasNone covers an install over an
// earlier version of the module that stored an install config: it is removed
// once the install succeeds, and only when the module declares none.
func TestAStoredInstallConfigIsRemovedWhenTheModuleHasNone(t *testing.T) {
	for name, test := range map[string]struct {
		hooks      tp_installer.ModuleInstallHooks
		installErr string
		kept       bool
	}{
		"the module has no install config": {
			hooks: &tp_installer.ModuleInstallHooksBase{},
		},
		"the install fails": {
			hooks:      &failingPostInstallHooks{},
			installErr: "post-install refused",
			kept:       true,
		},
		"the install command didn't pass on the config the module has": {
			hooks: &unvalidatedHooks{},
			kept:  true,
		},
	} {
		t.Run(name, func(t *testing.T) {
			server := installAnswering(t)
			installer, kubeClient := newFakeInstaller(t, nil, append(controlPlaneObjects(), storedInstallConfig())...)
			installer.ApiClient = server.Client()
			installer.ApiEndpoint = strings.TrimPrefix(server.URL, "http://")
			installer.Hooks = test.hooks

			err := installer.InstallTestModule()
			if test.installErr != "" {
				require.ErrorContains(t, err, test.installErr)
			} else {
				require.NoError(t, err)
			}

			stored, err := tp_installer.ModuleInputsStored(kubeClient, defaultThreeportNamespace, "test")
			require.NoError(t, err)
			assert.Equal(t, test.kept, stored)
		})
	}
}
