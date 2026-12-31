package installer

import (
	"io"
	"os"
	"path/filepath"
	"regexp"
	"strings"
	"testing"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"

	sdk "github.com/threeport/threeport/pkg/sdk/v0"
	"github.com/threeport/threeport/pkg/sdk/v0/gen"
	installer "github.com/threeport/threeport/pkg/threeport-installer/v0"
)

// generateInstaller writes a module's installer into a scratch directory and
// returns it.
func generateInstaller(t *testing.T) string {
	t.Helper()

	return generateInstallerWithConfig(t, &sdk.SdkConfig{ModuleName: "Widget", ApiNamespace: "widget.example.com"})
}

// generateInstallerWithConfig writes a module's installer for the given SDK
// config into a scratch directory and returns it.
func generateInstallerWithConfig(t *testing.T, sdkConfig *sdk.SdkConfig) string {
	t.Helper()

	t.Chdir(t.TempDir())
	require.NoError(t, GenInstaller(
		&gen.Generator{
			Module:     true,
			ModulePath: "example.com/widget-module",
			ApiObjectGroups: []gen.ApiObjectGroup{{
				ControllerDomain:    "Widget",
				ControllerName:      "widget-controller",
				ControllerShortName: "widget",
				ReconciledObjects: []gen.ReconciledObject{
					{Name: "WidgetInstance", Versions: []string{"v0"}},
				},
				ApiObjects: []*gen.ApiObject{
					{TypeName: "WidgetInstance", Version: "v0", Reconciler: true},
				},
			}},
		},
		sdkConfig,
	))
	generated, err := os.ReadFile(filepath.Join("pkg", "installer", "v0", "installer_gen.go"))
	require.NoError(t, err)

	return string(generated)
}

// TestAModuleConnectsToTheMessageBrokerOverTLS checks that a module's API
// server and controller get what they verify the control plane's message
// broker with: its CA's certificate, copied into the module's namespace and
// mounted where the copied config secrets point them.  Their credentials
// come in those config secrets.
func TestAModuleConnectsToTheMessageBrokerOverTLS(t *testing.T) {
	source := generateInstaller(t)

	for _, secret := range []string{"controller-config", installer.ThreeportApiConfigSecret, installer.NatsCACertSecretName} {
		assert.Contains(t, source, `tp_installer.CopySecret(
		i.KubeClient,
		*i.KubeRestMapper,
		"`+secret+`",`, "secret %s is not copied into the module's namespace", secret)
	}

	// the installer's copy refreshes a module's existing copies, which hold
	// the broker's settings from before it required TLS
	assert.NotContains(t, source, "func copySecret(")

	assert.Contains(t, source, "tpAuthVolumes = append(tpAuthVolumes, tp_installer.ModuleBrokerCAVolume())")
	assert.Contains(t, source, "tpAuthVolumeMounts = append(tpAuthVolumeMounts, tp_installer.ModuleBrokerCAVolumeMount())")
	assert.Contains(t, source, "tpAuthVolumeMounts = append(tpAuthVolumeMounts, tp_installer.ModuleBrokerCASystemVolumeMount())")

	// the CA's certificate is added before either deployment takes the volumes
	added := strings.Index(source, "tp_installer.ModuleBrokerCAVolume()")
	for _, use := range []*regexp.Regexp{
		regexp.MustCompile(`apiVolumes := tpAuthVolumes`),
		regexp.MustCompile(`"volumes":\s+tpAuthVolumes`),
	} {
		at := use.FindStringIndex(source)
		require.NotNil(t, at, "expected the generated installer to use %s", use)
		assert.Less(t, added, at[0], "the CA's certificate is added after %s", use)
	}
}

// TestAModuleInstallsIntoTheConnectedControlPlanesNamespace checks that the
// generated installer reads the namespace of the control plane its API client
// is connected to before it copies anything, and keeps a namespace it was given.
func TestAModuleInstallsIntoTheConnectedControlPlanesNamespace(t *testing.T) {
	source := generateInstaller(t)

	// assert the lookup uses the connected control plane, only for the default
	assert.Contains(t, source, "i.ThreeportNamespace != defaultThreeportNamespace || i.ApiClient == nil")
	assert.Contains(t, source, "client.GetSelfControlPlaneInstance(i.ApiClient, i.ApiEndpoint)")
	assert.Contains(t, source, "i.ThreeportNamespace = *controlPlane.Namespace")

	// assert the lookup comes before the first secret is copied
	lookup := strings.Index(source, "i.findThreeportNamespace()")
	firstCopy := strings.Index(source, "CopySecret(")
	require.NotEqual(t, -1, lookup)
	require.NotEqual(t, -1, firstCopy)
	assert.Less(t, lookup, firstCopy, "the namespace is read after a secret was copied")
}

// TestAModuleRefusesANamespaceAnotherControlPlaneOwns checks the generated installer rejects a taken namespace first.
func TestAModuleRefusesANamespaceAnotherControlPlaneOwns(t *testing.T) {
	source := generateInstaller(t)

	// assert the rejection uses the connected control plane and comes first
	reject := strings.Index(source, "tp_installer.RejectExistingModuleNamespace(")
	create := strings.Index(source, "create namespace")
	require.NotEqual(t, -1, reject)
	require.NotEqual(t, -1, create)
	assert.Less(t, reject, create)
	assert.Regexp(t, regexp.MustCompile(`RejectExistingModuleNamespace\(\s*i\.KubeClient,\s*i\.ModuleNamespace,\s*i\.ThreeportNamespace,\s*apiServerName,`), source)

	// assert the created namespace records that control plane
	assert.Contains(t, source, "tp_installer.ModuleNamespaceOwnerLabel: i.ThreeportNamespace")
}

// TestAModuleSpreadsAndProtectsItsReplicasLikeTheControlPlane checks that the
// generated installer gives the module API server and each controller the
// same pod anti-affinity and disruption budget the control plane gives its own
// components, so a node drain leaves one replica of each serving.
func TestAModuleSpreadsAndProtectsItsReplicasLikeTheControlPlane(t *testing.T) {
	source := generateInstaller(t)

	// assert the API server and the controller each prefer separate nodes
	assert.Equal(t, 2, strings.Count(source, "tp_installer.ComponentAntiAffinity("))

	// assert each applies a budget with the replica count it deploys with
	assert.Equal(t, 2, strings.Count(source, "tp_installer.ApplyComponentDisruptionBudget("))
	assert.Contains(t, source, "i.KubeRestMapper, i.ModuleNamespace, apiServerName, replicas)")

	// assert the budget is applied after the deployment it protects exists
	deployment := strings.Index(source, "failed to create/update widget API deployment")
	budget := strings.Index(source, "tp_installer.ApplyComponentDisruptionBudget(")
	require.NotEqual(t, -1, deployment)
	require.NotEqual(t, -1, budget)
	assert.Less(t, deployment, budget, "the budget is applied before the API deployment")
}

// indexOf returns where text first appears in source, failing if it doesn't.
func indexOf(t *testing.T, source, text string) int {
	t.Helper()

	at := strings.Index(source, text)
	require.NotEqual(t, -1, at, "expected the generated installer to contain %q", text)

	return at
}

// TestAModuleWithoutHooksGetsTheNoOpBase checks the installer holds the base
// hooks when the SDK config names none, and builds no hooks package import.
func TestAModuleWithoutHooksGetsTheNoOpBase(t *testing.T) {
	source := generateInstaller(t)

	assert.Contains(t, source, "Hooks tp_installer.ModuleInstallHooks")
	assert.Regexp(t, `func NewHooks\(\) tp_installer.ModuleInstallHooks \{\s+return &tp_installer.ModuleInstallHooksBase\{\}`, source)
	assert.Contains(t, source, "Hooks:              NewHooks(),")
	assert.NotContains(t, source, "/hooks\"")
}

// TestAModuleWithHooksGetsItsHooks checks the installer holds what the module's
// constructor returns.
func TestAModuleWithHooksGetsItsHooks(t *testing.T) {
	source := generateInstallerWithConfig(t, &sdk.SdkConfig{
		ModuleName:   "Widget",
		ApiNamespace: "widget.example.com",
		Installer: sdk.InstallerConfig{Hooks: &sdk.InstallHooks{
			PackagePath: "example.com/widget-module/pkg/installer/v0/hooks",
			FuncName:    "NewInstallHooks",
		}},
	})

	assert.Contains(t, source, `"example.com/widget-module/pkg/installer/v0/hooks"`)
	assert.Regexp(t, `func NewHooks\(\) tp_installer.ModuleInstallHooks \{\s+return hooks.NewInstallHooks\(\)`, source)
	assert.Contains(t, source, "Hooks:              NewHooks(),")
	assert.NotContains(t, source, "ModuleInstallHooksBase{}")
}

// TestTheInstallerCallsItsHooksInOrder checks each hook runs at the point the
// architecture lists, with the context built after the control plane's
// namespace is resolved.
func TestTheInstallerCallsItsHooksInOrder(t *testing.T) {
	source := generateInstaller(t)

	ordered := []string{
		"i.ThreeportNamespace = *controlPlane.Namespace",
		"hookCtx := i.hookContext()",
		"i.Hooks.Validate(hookCtx)",
		"tp_installer.RejectExistingModuleNamespace(",
		"failed to create/update widget module namespace",
		"i.Hooks.PreInstall(hookCtx)",
		"tp_installer.InstallModuleDatabasePolicy(",
		"tp_installer.CopySecret(",
		"tp_installer.ApplyComponentHook(i.Hooks, hookCtx, apiServerName, widgetApiDeploy)",
		"failed to create/update widget API deployment",
		"tp_installer.ApplyComponentHook(i.Hooks, hookCtx, apiServerName, widgetApiService)",
		"failed to create/updated widget API service",
		`tp_installer.ApplyComponentHook(i.Hooks, hookCtx, "threeport-widget-widget-controller"`,
		"failed to create/update widget controller deployment",
		"i.Hooks.PostInstall(hookCtx)",
		"tp_installer.StoreModuleInstallInputs(",
	}
	previous := -1
	for _, text := range ordered {
		at := indexOf(t, source, text)
		assert.Greater(t, at, previous, "%q is out of order", text)
		previous = at
	}

	// every manifest the installer applies is offered to the hooks first: the
	// API deployment and service and one deployment per controller
	assert.Equal(t, 3, strings.Count(source, "tp_installer.ApplyComponentHook("))
}

// TestTheInstallerGivesItsHooksWhatItHas checks the context carries the
// installer's clients and settings.
func TestTheInstallerGivesItsHooksWhatItHas(t *testing.T) {
	source := generateInstaller(t)

	for _, field := range []string{
		"KubeClient:", "KubeRestMapper:", "ApiClient:", "ApiEndpoint:", "ThreeportConfig:",
		"ControlPlaneName:", "ControlPlaneNamespace:     i.ThreeportNamespace",
		"KubernetesRuntimeInstance:", "ModuleNamespace:", "AuthEnabled:",
		"ImageNamespace:            i.ControlPlaneImageRepo", "ImageTag:", "InstallConfig:",
	} {
		assert.Contains(t, source, field)
	}
}

// captureStdout returns what fn prints to standard output, which is where the
// generator reports to the developer.
func captureStdout(t *testing.T, fn func()) string {
	t.Helper()

	reader, writer, err := os.Pipe()
	require.NoError(t, err)
	original := os.Stdout
	os.Stdout = writer
	defer func() { os.Stdout = original }()

	fn()

	require.NoError(t, writer.Close())
	out, err := io.ReadAll(reader)
	require.NoError(t, err)

	return string(out)
}

// generateExcludedInstaller runs the installer generator for a module that
// excludes installer_gen.go, with the given hooks, and returns what it printed.
func generateExcludedInstaller(t *testing.T, hooks *sdk.InstallHooks) string {
	t.Helper()

	t.Chdir(t.TempDir())

	return captureStdout(t, func() {
		require.NoError(t, GenInstaller(
			&gen.Generator{Module: true, ModulePath: "example.com/widget-module"},
			&sdk.SdkConfig{
				ModuleName:   "Widget",
				ApiNamespace: "widget.example.com",
				ExcludeFiles: []string{installerFilepath},
				Installer:    sdk.InstallerConfig{Hooks: hooks},
			},
		))
	})
}

// TestHooksOnAnExcludedInstallerAreReported checks a module that excludes the
// installer is told its hooks never run, and that no installer is written.
func TestHooksOnAnExcludedInstallerAreReported(t *testing.T) {
	output := generateExcludedInstaller(t, &sdk.InstallHooks{
		PackagePath: "example.com/widget-module/pkg/installer/v0/hooks",
		FuncName:    "NewInstallHooks",
	})

	assert.NoFileExists(t, installerFilepath)
	assert.Contains(t, output, "warning: Installer.Hooks is set but "+installerFilepath+" is excluded, so the hooks never run")
}

// TestAnExcludedInstallerWithoutHooksIsNotWarnedAbout checks the warning is
// only for a module that configured hooks.
func TestAnExcludedInstallerWithoutHooksIsNotWarnedAbout(t *testing.T) {
	output := generateExcludedInstaller(t, nil)

	assert.NoFileExists(t, installerFilepath)
	assert.Contains(t, output, "source code generation skipped for "+installerFilepath)
	assert.NotContains(t, output, "hooks never run")
}

// TestTheInstallerValidatesBeforeItChangesTheCluster checks a failed Validate
// stops the install before the first write: the namespace check and the
// namespace's creation come after it, and nothing the installer does earlier
// writes.
func TestTheInstallerValidatesBeforeItChangesTheCluster(t *testing.T) {
	source := generateInstaller(t)

	validate := indexOf(t, source, "i.Hooks.Validate(hookCtx)")
	for _, write := range []string{
		"tp_installer.RejectExistingModuleNamespace(",
		"kube.CreateOrUpdateResource(",
		"tp_installer.CopySecret(",
	} {
		assert.Less(t, validate, indexOf(t, source, write), "Validate must run before %s", write)
	}
	assert.Equal(t, 1, strings.Count(source, "i.Hooks.Validate(hookCtx)"))
}

// TestTheInstallerStoresTheInstallConfigInTheControlPlanesNamespace checks the
// install config goes to the control plane's namespace under the module's name,
// and only when the module has one.
func TestTheInstallerStoresTheInstallConfigInTheControlPlanesNamespace(t *testing.T) {
	source := generateInstaller(t)

	assert.Regexp(t, `if i\.InstallConfig != nil \{\s+if err := tp_installer\.StoreModuleInstallInputs\(\s+i\.KubeClient,\s+\*i\.KubeRestMapper,\s+i\.ThreeportNamespace,\s+"widget",\s+i\.InstallConfig,`, source)
}

// TestAModuleRefusesToInstallDuringItsUninstall checks that the generated
// installer refuses before it changes anything.
func TestAModuleRefusesToInstallDuringItsUninstall(t *testing.T) {
	source := generateInstaller(t)

	reject := strings.Index(source, `tp_installer.RejectUninstallingModule(
		i.KubeClient,
		i.ApiClient,
		i.ApiEndpoint,
		i.ThreeportNamespace,
		"widget",
		"widget.example.com/widget-module-api",
	)`)
	lookup := strings.Index(source, "err := i.findThreeportNamespace()")
	create := strings.Index(source, "// create namespace")
	require.NotEqual(t, -1, reject)
	assert.Less(t, lookup, reject, "the control plane's namespace is not known yet")
	assert.Less(t, reject, create)
}

// TestTheUninstallCoversTheWholeModule checks what the generated uninstall gives
// the library: every controller deployment the install creates, and every type in
// every version, listed with the module's own client.
func TestTheUninstallCoversTheWholeModule(t *testing.T) {
	t.Chdir(t.TempDir())
	version := func(version string, types ...string) gen.VersionedApiObjectCollection {
		var objects []*gen.ApiObject
		for _, typeName := range types {
			objects = append(objects, &gen.ApiObject{TypeName: typeName, Version: version})
		}

		return gen.VersionedApiObjectCollection{
			Version:                  version,
			VersionedApiObjectGroups: []gen.VersionedApiObjectGroup{{Name: "widget", ApiObjects: objects}},
		}
	}
	require.NoError(t, GenInstaller(
		&gen.Generator{
			Module:     true,
			ModulePath: "example.com/big-widget-module",
			ApiObjectGroups: []gen.ApiObjectGroup{
				{ControllerShortName: "widget", ReconciledObjects: []gen.ReconciledObject{{Name: "WidgetInstance", Versions: []string{"v0"}}}},
				{ControllerShortName: "policy"},
				{ControllerShortName: "gadget", ReconciledObjects: []gen.ReconciledObject{{Name: "Gadget", Versions: []string{"v0"}}}},
			},
			VersionedApiObjectCollections: []gen.VersionedApiObjectCollection{
				version("v0", "WidgetInstance", "WidgetPolicy"), version("v1", "WidgetInstance"),
			},
		},
		&sdk.SdkConfig{ModuleName: "BigWidget", ApiNamespace: "widget.example.com"},
	))
	generated, err := os.ReadFile(filepath.Join("pkg", "installer", "v0", "installer_gen.go"))
	require.NoError(t, err)
	source := string(generated)

	_, uninstall, found := strings.Cut(source, "func (i *Installer) UninstallBigWidgetModule() error {")
	require.True(t, found)
	uninstall, _, _ = strings.Cut(uninstall, "\n}\n")
	assert.Contains(t, uninstall, "i.findThreeportNamespace()")
	assert.Regexp(t, `Module:\s+"big-widget",`, uninstall)
	assert.Regexp(t, `ModuleApiName:\s+"widget.example.com/big-widget-module-api",`, uninstall)
	assert.Regexp(t, `ApiServerName:\s+apiServerName,`, uninstall)
	assert.Regexp(t, `KeepData:\s+i.KeepData,`, uninstall)
	assert.Regexp(t, `Hooks:\s+i.Hooks,`, uninstall)
	assert.Regexp(t, `Context:\s+i.hookContext\(\),`, uninstall)

	controllers := regexp.MustCompile(`"threeport-big-widget-[a-z]+-controller"`)
	assert.Equal(t, []string{
		`"threeport-big-widget-widget-controller"`, `"threeport-big-widget-gadget-controller"`,
	}, controllers.FindAllString(uninstall, -1))
	assert.Equal(t, []string{
		`ModuleObjects("v0.WidgetInstance", client_v0.GetWidgetInstances)`,
		`ModuleObjects("v0.WidgetPolicy", client_v0.GetWidgetPolicies)`,
		`ModuleObjects("v1.WidgetInstance", client_v1.GetWidgetInstances)`,
	}, regexp.MustCompile(`ModuleObjects\(.*\)`).FindAllString(uninstall, -1))
	assert.Contains(t, source, `client_v1 "example.com/big-widget-module/pkg/client/v1"`)
}

// TestTheInstallerRemovesAStoredInstallConfigTheModuleNoLongerHas checks the
// other branch: with no install config, and hooks that declare none, the stored
// one is removed, and only after the post-install hook.
func TestTheInstallerRemovesAStoredInstallConfigTheModuleNoLongerHas(t *testing.T) {
	source := generateInstaller(t)

	assert.Regexp(t, `\} else if i\.Hooks\.Config\(\) == nil \{\s+if err := tp_installer\.DeleteModuleInstallInputs\(\s+i\.KubeClient,\s+i\.ThreeportNamespace,\s+"widget",`, source)
	assert.Greater(t,
		indexOf(t, source, "tp_installer.DeleteModuleInstallInputs("),
		indexOf(t, source, "i.Hooks.PostInstall(hookCtx)"),
		"a failed install must keep the stored config",
	)
}
