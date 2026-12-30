package cli

import (
	"go/ast"
	"go/parser"
	"go/token"
	"io"
	"os"
	"path/filepath"
	"regexp"
	"strconv"
	"strings"
	"testing"

	"github.com/spf13/pflag"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"

	sdk "github.com/threeport/threeport/pkg/sdk/v0"
	"github.com/threeport/threeport/pkg/sdk/v0/gen"
	installer "github.com/threeport/threeport/pkg/threeport-installer/v0"
)

// TestGenPluginInstallCmd_PreRunUsesLocalFunc is a regression test for a bug
// where the generated install command's PreRun was wired to the imported
// threeport/cmd/tptctl/cmd package's CommandPreRunFunc instead of the
// module's own local one (defined in the module's generated root_gen.go).
//
// The imported function reads from that package's own, never-populated
// package-level cliArgs, since an extension module's plugin binary runs as
// a standalone subprocess rather than executing tptctl's own cobra tree in
// process (see cmd/tptctl/cmd/root.go's Execute(), which exec's the plugin).
// The practical effect: --threeport-config (and any other global/persistent
// flag) was silently ignored by every generated module's `install` command,
// which always fell back to the default ~/.threeport/config.yaml path.
//
// Found and originally patched by hand in django-threeport-module
// (threeport/django-threeport-module#7, fixed in #8) before being traced
// back to this generator.
func TestGenPluginInstallCmd_PreRunUsesLocalFunc(t *testing.T) {
	tmpDir := t.TempDir()
	t.Chdir(tmpDir)

	testGen := &gen.Generator{ModulePath: "example.com/testmodule"}
	testSdkConfig := &sdk.SdkConfig{
		ModuleName:   "testmodule",
		ApiNamespace: "example.com",
	}

	if err := GenPluginInstallCmd(testGen, testSdkConfig); err != nil {
		t.Fatalf("GenPluginInstallCmd returned an error: %v", err)
	}

	generatedPath := filepath.Join(tmpDir, "cmd", "testmodule", "cmd", "install_gen.go")
	src, err := os.ReadFile(generatedPath)
	if err != nil {
		t.Fatalf("failed to read generated file %s: %v", generatedPath, err)
	}
	text := string(src)

	if strings.Contains(text, "tptctl_cmd.CommandPreRunFunc") {
		t.Errorf(
			"generated install_gen.go wires PreRun to the imported tptctl_cmd.CommandPreRunFunc; " +
				"this reads from that package's own, never-populated cliArgs and silently ignores " +
				"--threeport-config in the plugin subprocess - PreRun should reference the module's own " +
				"local CommandPreRunFunc instead, matching every other generated command (see command.go)",
		)
	}
	// checked as its own exact assignment, not just "both substrings appear
	// somewhere in the file": PreRun: other.CommandPreRunFunc would satisfy
	// two independent Contains checks just as well as the correct,
	// unqualified assignment would, without actually fixing anything. The
	// whitespace after the colon isn't a single space in the real output -
	// gofmt aligns Dict keys in this struct literal against the longest one
	// (SilenceUsage:), so PreRun: renders with extra padding - hence \s+
	// rather than a literal single space.
	if !regexp.MustCompile(`PreRun:\s+CommandPreRunFunc,`).MatchString(text) {
		t.Fatalf("generated install_gen.go does not wire PreRun to the unqualified local CommandPreRunFunc - generator output may have changed shape:\n%s", text)
	}

	// tptctl_cmd must remain imported and used for GetClientContext in Run -
	// only the PreRun wiring itself is wrong, not the import.
	if !strings.Contains(text, "tptctl_cmd") {
		t.Error("generated install_gen.go no longer references tptctl_cmd at all - GetClientContext should still be called through it in Run")
	}
	if !strings.Contains(text, "cli.InstallThroughController") {
		t.Error("generated install_gen.go does not call cli.InstallThroughController")
	}
	if !strings.Contains(text, `"child-control-plane-name"`) {
		t.Error("generated install_gen.go does not register --child-control-plane-name")
	}
	// the root command owns -i/--control-plane-name, and a local flag of that
	// name would hide it
	if strings.Contains(text, `"control-plane-name"`) {
		t.Error("generated install_gen.go registers --control-plane-name")
	}
	if !strings.Contains(text, `"example.com/testmodule-module-api"`) {
		t.Error("generated install_gen.go does not pass the registered module API name")
	}
	if !regexp.MustCompile(`if delegated \{\s+cli\.Complete\("module install started"\)\s+return\s+\}`).MatchString(text) {
		t.Error("generated install_gen.go does not return after a delegated install")
	}
	if !strings.Contains(text, `"`+installer.ModuleNamespaceFlag+`"`) {
		t.Error("generated install_gen.go does not register --module-namespace")
	}
	if !strings.Contains(text, "moduleNamespace,") {
		t.Error("generated install_gen.go does not pass the module namespace to the controller")
	}
	if !strings.Contains(text, "inst.ModuleNamespace = moduleNamespace") {
		t.Error("generated install_gen.go does not set the installer namespace from the flag")
	}
}

// generateInstallCmd generates the install command for a module called
// testmodule in a scratch directory, which it makes the working directory, and
// returns the SDK config used.
func generateInstallCmd(t *testing.T) *sdk.SdkConfig {
	t.Helper()
	t.Chdir(t.TempDir())

	sdkConfig := &sdk.SdkConfig{ModuleName: "testmodule", ApiNamespace: "example.com"}
	require.NoError(t, GenPluginInstallCmd(&gen.Generator{ModulePath: "example.com/testmodule"}, sdkConfig))

	return sdkConfig
}

var (
	installGenPath = filepath.Join("cmd", "testmodule", "cmd", "install_gen.go")
	installPath    = filepath.Join("cmd", "testmodule", "cmd", "install.go")
)

// TestInstallCmdIsBoilerplate covers where the install command lands and how
// it is marked: as install_gen.go, boilerplate, with no install.go scaffolding.
func TestInstallCmdIsBoilerplate(t *testing.T) {
	generateInstallCmd(t)

	src, err := os.ReadFile(installGenPath)
	require.NoError(t, err)
	assert.True(t, strings.HasPrefix(string(src), "// "+sdk.HeaderCommentGenNoEdit), "install_gen.go must be marked as boilerplate")
	assert.NotContains(t, string(src), "scaffolding generated by")

	_, err = os.Stat(installPath)
	assert.ErrorIs(t, err, os.ErrNotExist, "the SDK must not scaffold install.go")
}

// TestInstallCmdKeepsTheFlagsTheInstallJobPasses covers the flags and defaults
// that the install job passes to plugins, including plugins built from older
// SDK versions. Renaming any of them breaks those installs.
func TestInstallCmdKeepsTheFlagsTheInstallJobPasses(t *testing.T) {
	generateInstallCmd(t)

	src, err := os.ReadFile(installGenPath)
	require.NoError(t, err)
	text := string(src)

	// each flag's name, shorthand and default value
	assert.Regexp(t, `"control-plane-image-namespace",\s+"r",\s+installer\.ReleaseImageNamespace,`, text)
	assert.Regexp(t, `"control-plane-image-tag",\s+"t",\s+version\.GetVersion\(\),`, text)
	assert.Regexp(t, `"`+installer.ModuleNamespaceFlag+`",\s+"",`, text)
	assert.Contains(t, text, `"debug"`)
	assert.Contains(t, text, `"image-pull-secret-file"`)
}

// TestInstallCmdUsesTheClusterAddressInTheInstallJob covers the install job on
// a runtime whose recorded API endpoint a pod cannot reach, such as kind's host
// address. The job runs in the control plane's cluster, so it must tell
// kube.GetClient that the caller runs in the control plane. A fixed false
// dials the recorded endpoint and fails there.
func TestInstallCmdUsesTheClusterAddressInTheInstallJob(t *testing.T) {
	generateInstallCmd(t)

	src, err := os.ReadFile(installGenPath)
	require.NoError(t, err)

	assert.Regexp(
		t,
		`kube\.GetClient\(\s*&kubeRuntimes\[0\],\s*os\.Getenv\("`+installer.ModuleInstallJobEnv+`"\) != "",`,
		string(src),
		"the Kubernetes client must use the in-cluster address when the install job sets "+installer.ModuleInstallJobEnv,
	)
}

// TestInstallCmdGivesTheInstallerWhatHooksNeed covers the values the module's
// install hooks get from the install command: the Threeport config, the name
// of the control plane it is connected to and the control plane's Kubernetes
// runtime instance.
func TestInstallCmdGivesTheInstallerWhatHooksNeed(t *testing.T) {
	generateInstallCmd(t)

	src, err := os.ReadFile(installGenPath)
	require.NoError(t, err)
	text := string(src)

	assert.Contains(t, text, "inst.ThreeportConfig = threeportConfig")
	assert.Contains(t, text, "inst.ControlPlaneName = requestedControlPlane")
	assert.Contains(t, text, "inst.KubernetesRuntimeInstance = &kubeRuntimes[0]")
}

// TestInstallCmdLeavesAnExcludedInstallerAlone covers a module that keeps its
// own installer by excluding installer_gen.go. Its installer has none of the
// fields the install hooks are given, so the generated command must not assign
// them, or the plugin stops compiling when the module regenerates.
func TestInstallCmdLeavesAnExcludedInstallerAlone(t *testing.T) {
	t.Chdir(t.TempDir())
	sdkConfig := &sdk.SdkConfig{
		ModuleName:   "testmodule",
		ApiNamespace: "example.com",
		ExcludeFiles: []string{filepath.Join("pkg", "installer", "v0", "installer_gen.go")},
	}
	require.NoError(t, GenPluginInstallCmd(&gen.Generator{ModulePath: "example.com/testmodule"}, sdkConfig))

	src, err := os.ReadFile(installGenPath)
	require.NoError(t, err)
	text := string(src)

	for _, field := range []string{"ThreeportConfig", "ControlPlaneName", "KubernetesRuntimeInstance"} {
		assert.NotContains(t, text, "inst."+field)
	}

	// the fields every installer has had since before hooks are still set
	assert.Contains(t, text, "inst.ApiClient = apiClient")
	assert.Contains(t, text, "inst.ImagePullSecretFile = imagePullSecretFile")
}

// TestInstallCmdIsRegeneratedOverEdits covers boilerplate semantics: a run of
// the generator replaces whatever is in install_gen.go.
func TestInstallCmdIsRegeneratedOverEdits(t *testing.T) {
	sdkConfig := generateInstallCmd(t)
	require.NoError(t, os.WriteFile(installGenPath, []byte("package cmd // hand edit\n"), 0600))

	require.NoError(t, GenPluginInstallCmd(&gen.Generator{ModulePath: "example.com/testmodule"}, sdkConfig))

	src, err := os.ReadFile(installGenPath)
	require.NoError(t, err)
	assert.NotContains(t, string(src), "hand edit")
	assert.Contains(t, string(src), "installCmd")
}

// TestInstallCmdHonorsExcludeFiles covers a module that excludes the file from
// generation.
func TestInstallCmdHonorsExcludeFiles(t *testing.T) {
	t.Chdir(t.TempDir())

	sdkConfig := &sdk.SdkConfig{
		ModuleName:   "testmodule",
		ApiNamespace: "example.com",
		ExcludeFiles: []string{installGenPath},
	}
	require.NoError(t, GenPluginInstallCmd(&gen.Generator{ModulePath: "example.com/testmodule"}, sdkConfig))

	_, err := os.Stat(installGenPath)
	assert.ErrorIs(t, err, os.ErrNotExist)
}

// TestFindScaffoldedInstallCmd covers which install.go files are reported:
// only one that defines installCmd, which would clash with install_gen.go.
func TestFindScaffoldedInstallCmd(t *testing.T) {
	sdkConfig := &sdk.SdkConfig{ModuleName: "testmodule"}

	tests := []struct {
		name    string
		source  *string
		want    string
		wantErr bool
	}{
		{name: "no install.go", source: nil, want: ""},
		{
			name:   "scaffolded install command",
			source: ptr("package cmd\n\nvar installCmd = struct{}{}\n"),
			want:   installPath,
		},
		{
			name:   "installCmd in a var block",
			source: ptr("package cmd\n\nvar (\n\tdebug bool\n\tinstallCmd = struct{}{}\n)\n"),
			want:   installPath,
		},
		{
			name:   "installCmd only in a comment",
			source: ptr("package cmd\n\n// installCmd is mentioned here\nvar other = 1\n"),
			want:   "",
		},
		{
			name:   "a different install command variable",
			source: ptr("package cmd\n\nvar installCmdExtra = 1\n"),
			want:   "",
		},
		{name: "install.go that does not parse", source: ptr("not go"), wantErr: true},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			t.Chdir(t.TempDir())
			if tt.source != nil {
				require.NoError(t, os.MkdirAll(filepath.Dir(installPath), 0755))
				require.NoError(t, os.WriteFile(installPath, []byte(*tt.source), 0600))
			}

			got, err := findScaffoldedInstallCmd(sdkConfig)
			if tt.wantErr {
				assert.Error(t, err)
				return
			}
			require.NoError(t, err)
			assert.Equal(t, tt.want, got)
		})
	}
}

// TestRegenerationKeepsAScaffoldedInstallCmd covers the migration path: the
// generator reports an old install.go but leaves it for the developer to delete.
func TestRegenerationKeepsAScaffoldedInstallCmd(t *testing.T) {
	sdkConfig := generateInstallCmd(t)
	old := "package cmd\n\nvar installCmd = struct{}{}\n"
	require.NoError(t, os.WriteFile(installPath, []byte(old), 0600))

	output := captureStdout(t, func() {
		require.NoError(t, GenPluginInstallCmd(&gen.Generator{ModulePath: "example.com/testmodule"}, sdkConfig))
	})
	assert.Contains(t, output, "conflicts with the generated "+installGenPath, "the developer must be told to delete install.go")

	got, err := os.ReadFile(installPath)
	require.NoError(t, err)
	assert.Equal(t, old, string(got), "install.go must not be modified or deleted")
	_, err = os.Stat(installGenPath)
	assert.NoError(t, err)

	path, err := findScaffoldedInstallCmd(sdkConfig)
	require.NoError(t, err)
	assert.Equal(t, installPath, path)
}

// TestScaffoldedInstallCmdWarning covers what the developer is told: which file
// conflicts, what to do with module flags and what to delete.
func TestScaffoldedInstallCmdWarning(t *testing.T) {
	msg := scaffoldedInstallCmdWarning(installPath, &sdk.SdkConfig{ModuleName: "testmodule"})

	assert.Contains(t, msg, installPath)
	assert.Contains(t, msg, installGenPath)
	assert.Contains(t, msg, "installCmd")
	assert.Contains(t, msg, "Move any module flags into install hooks")
	assert.Contains(t, msg, "delete "+installPath)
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

// ownInstallCmd is a module's hand-written install command, which defines
// installCmd as the scaffolded one did.
const ownInstallCmd = "package cmd\n\nvar installCmd = struct{}{} // the module's own\n"

// TestInstallCmdHonorsAnInstallGoExclusion covers a module that listed install.go
// in ExcludeFiles to keep its own install command. That opt-out still holds:
// generating install_gen.go beside it would define installCmd twice and break
// the plugin build, and telling the developer to delete install.go would remove
// the module's only install command.
func TestInstallCmdHonorsAnInstallGoExclusion(t *testing.T) {
	t.Chdir(t.TempDir())
	require.NoError(t, os.MkdirAll(filepath.Dir(installPath), 0755))
	require.NoError(t, os.WriteFile(installPath, []byte(ownInstallCmd), 0600))

	sdkConfig := &sdk.SdkConfig{
		ModuleName:   "testmodule",
		ApiNamespace: "example.com",
		ExcludeFiles: []string{installPath},
	}
	output := captureStdout(t, func() {
		require.NoError(t, GenPluginInstallCmd(&gen.Generator{ModulePath: "example.com/testmodule"}, sdkConfig))
	})

	_, err := os.Stat(installGenPath)
	assert.ErrorIs(t, err, os.ErrNotExist, "no second install command may be generated")
	got, err := os.ReadFile(installPath)
	require.NoError(t, err)
	assert.Equal(t, ownInstallCmd, string(got))

	assert.Contains(t, output, "skipped for "+installGenPath)
	assert.Contains(t, output, "remove "+installPath+" from ExcludeFiles", "the developer must be told how to migrate")
	assert.NotContains(t, output, "conflicts with the generated", "install.go is the module's only install command")
}

// TestInstallCmdExclusionWithAStaleInstallGenWarns covers a module that
// generated install_gen.go, then listed install.go in ExcludeFiles to keep its
// own install command without deleting the old install_gen.go. The two define
// installCmd, so the module does not compile, and the generator must say why and
// what to delete. It leaves the file for the developer.
func TestInstallCmdExclusionWithAStaleInstallGenWarns(t *testing.T) {
	t.Chdir(t.TempDir())
	require.NoError(t, os.MkdirAll(filepath.Dir(installPath), 0755))
	require.NoError(t, os.WriteFile(installPath, []byte(ownInstallCmd), 0600))
	stale := "package cmd\n\nvar installCmd = struct{}{} // generated earlier\n"
	require.NoError(t, os.WriteFile(installGenPath, []byte(stale), 0600))

	sdkConfig := &sdk.SdkConfig{
		ModuleName:   "testmodule",
		ApiNamespace: "example.com",
		ExcludeFiles: []string{installPath},
	}
	output := captureStdout(t, func() {
		require.NoError(t, GenPluginInstallCmd(&gen.Generator{ModulePath: "example.com/testmodule"}, sdkConfig))
	})

	assert.Contains(t, output, "stale generated install command", "the developer must be told install_gen.go is stale")
	assert.Contains(t, output, "Delete "+installGenPath)
	assert.Contains(t, output, installPath, "the message must name the install.go it clashes with")

	got, err := os.ReadFile(installGenPath)
	require.NoError(t, err)
	assert.Equal(t, stale, string(got), "install_gen.go must be neither regenerated nor deleted")
	got, err = os.ReadFile(installPath)
	require.NoError(t, err)
	assert.Equal(t, ownInstallCmd, string(got))
}

// TestInstallCmdExclusionWithANonClashingInstallGoDoesNotWarnAboutInstallGen
// covers the same exclusion when the module's install.go does not define
// installCmd. The files do not clash, so there is nothing to report.
func TestInstallCmdExclusionWithANonClashingInstallGoDoesNotWarnAboutInstallGen(t *testing.T) {
	t.Chdir(t.TempDir())
	require.NoError(t, os.MkdirAll(filepath.Dir(installPath), 0755))
	require.NoError(t, os.WriteFile(installPath, []byte("package cmd\n\nvar other = 1\n"), 0600))
	require.NoError(t, os.WriteFile(installGenPath, []byte("package cmd\n\nvar installCmd = 1\n"), 0600))

	sdkConfig := &sdk.SdkConfig{
		ModuleName:   "testmodule",
		ApiNamespace: "example.com",
		ExcludeFiles: []string{installPath},
	}
	output := captureStdout(t, func() {
		require.NoError(t, GenPluginInstallCmd(&gen.Generator{ModulePath: "example.com/testmodule"}, sdkConfig))
	})

	assert.NotContains(t, output, "stale generated install command")
}

// TestInstallCmdExcludedFromGenerationDoesNotWarn covers a module that excludes
// install_gen.go itself and has no such file. Nothing is generated, so install.go
// is its only install command, conflicts with nothing and is not reported.
func TestInstallCmdExcludedFromGenerationDoesNotWarn(t *testing.T) {
	t.Chdir(t.TempDir())
	require.NoError(t, os.MkdirAll(filepath.Dir(installPath), 0755))
	require.NoError(t, os.WriteFile(installPath, []byte(ownInstallCmd), 0600))

	sdkConfig := &sdk.SdkConfig{
		ModuleName:   "testmodule",
		ApiNamespace: "example.com",
		ExcludeFiles: []string{installGenPath},
	}
	output := captureStdout(t, func() {
		require.NoError(t, GenPluginInstallCmd(&gen.Generator{ModulePath: "example.com/testmodule"}, sdkConfig))
	})

	_, err := os.Stat(installGenPath)
	assert.ErrorIs(t, err, os.ErrNotExist)
	assert.NotContains(t, output, "conflicts with the generated")
}

// TestInstallCmdExcludedButPresentStillWarns covers a module that excludes
// install_gen.go because it maintains its own copy, and still has an install.go
// that defines installCmd. The two files do clash, so it is reported.
func TestInstallCmdExcludedButPresentStillWarns(t *testing.T) {
	t.Chdir(t.TempDir())
	require.NoError(t, os.MkdirAll(filepath.Dir(installPath), 0755))
	require.NoError(t, os.WriteFile(installPath, []byte(ownInstallCmd), 0600))
	own := "package cmd\n\nvar installGenOwn = 1\n"
	require.NoError(t, os.WriteFile(installGenPath, []byte(own), 0600))

	sdkConfig := &sdk.SdkConfig{
		ModuleName:   "testmodule",
		ApiNamespace: "example.com",
		ExcludeFiles: []string{installGenPath},
	}
	output := captureStdout(t, func() {
		require.NoError(t, GenPluginInstallCmd(&gen.Generator{ModulePath: "example.com/testmodule"}, sdkConfig))
	})

	got, err := os.ReadFile(installGenPath)
	require.NoError(t, err)
	assert.Equal(t, own, string(got), "an excluded file must not be regenerated")
	assert.Contains(t, output, "conflicts with the generated "+installGenPath)
}

func ptr[T any](v T) *T { return &v }

// generatedInstallCmd returns the text of the install command generated for a
// module that excludes nothing, or for one that excludes its installer.
func generatedInstallCmd(t *testing.T, excludeInstaller bool) string {
	t.Helper()
	t.Chdir(t.TempDir())

	sdkConfig := &sdk.SdkConfig{ModuleName: "testmodule", ApiNamespace: "example.com"}
	if excludeInstaller {
		sdkConfig.ExcludeFiles = []string{filepath.Join("pkg", "installer", "v0", "installer_gen.go")}
	}
	require.NoError(t, GenPluginInstallCmd(&gen.Generator{ModulePath: "example.com/testmodule"}, sdkConfig))

	src, err := os.ReadFile(installGenPath)
	require.NoError(t, err)

	return string(src)
}

// TestInstallCmdReadsAnInstallConfig covers the flag and the steps that fill the
// module's install config: the file, then the module's flags over it.
func TestInstallCmdReadsAnInstallConfig(t *testing.T) {
	text := generatedInstallCmd(t, false)

	assert.Regexp(t, `"`+installer.ModuleInputsFlag+`",\s+"",`, text)
	assert.Regexp(t, `StringVar\(\s+&installConfigFile,`, text)
	assert.Contains(t, text, "installConfig, err := tp_installer.LoadModuleInstallInputs(")
	assert.Regexp(t, `LoadModuleInstallInputs\(installHooks, installConfigFile, moduleFlags\)`, text)
	assert.Regexp(t, `moduleFlags, err = tp_installer\.AddModuleFlags\(\s*installHooks, installCmd\.Flags\(\)`, text)

	// the module's flags are added after the command's own, so a clash is found
	assert.Greater(t, strings.Index(text, "AddModuleFlags("), strings.Index(text, `"image-pull-secret-file"`))
}

// TestInstallCmdSharesItsHooksWithTheInstaller covers the one set of hooks: the
// ones the command registers flags on are the ones the installer calls.
func TestInstallCmdSharesItsHooksWithTheInstaller(t *testing.T) {
	text := generatedInstallCmd(t, false)

	assert.Contains(t, text, "var installHooks = installer.NewHooks()")
	assert.Contains(t, text, "inst.Hooks = installHooks")
	assert.Contains(t, text, "inst.InstallConfig = installConfig")
}

// TestInstallCmdCarriesTheInstallConfigToAChild covers an install on another
// control plane: the command hands the install config to the call that stores it
// in the child's namespace, with whether the user supplied a file or a flag, and
// no longer refuses either.
func TestInstallCmdCarriesTheInstallConfigToAChild(t *testing.T) {
	text := generatedInstallCmd(t, false)

	assert.NotContains(t, text, "cli.InstallDelegates(")
	assert.NotContains(t, text, "can't be used with --child-control-plane-name")
	assert.Contains(t, text, "cli.InstallThroughControllerWithInputs(")
	assert.Regexp(t, `(?s)installInputs := &cli\.ModuleInstallInputs\{.*Config:\s+installConfig,`, text)
	assert.Regexp(t, `Supplied:\s+installConfigFile != "" \|\| moduleFlags\.Changed\(\),`, text)
	assert.Less(t,
		strings.Index(text, "installInputs := "),
		strings.Index(text, "cli.InstallThroughControllerWithInputs("),
		"the inputs are built before the install is recorded",
	)
}

// TestInstallCmdOfAnExcludedInstallerTakesNoHooks covers a module that keeps its
// own installer.  It has no hooks and no field for them, so the command uses the
// no-op base: it rejects an install config file, adds no flags and assigns
// nothing to the installer.
func TestInstallCmdOfAnExcludedInstallerTakesNoHooks(t *testing.T) {
	text := generatedInstallCmd(t, true)

	assert.Contains(t, text, "var installHooks = &tp_installer.ModuleInstallHooksBase{}")
	assert.NotContains(t, text, "NewHooks()")
	assert.NotContains(t, text, "inst.Hooks")
	assert.NotContains(t, text, "inst.InstallConfig")
	// the config is loaded, to reject a file, and then unused
	assert.Contains(t, text, "LoadModuleInstallInputs(")
	assert.Contains(t, text, "_ = installConfig")
}

// clashingHooks add one flag to the install command.
type clashingHooks struct {
	installer.ModuleInstallHooksBase
	name, shorthand string
}

// Flags adds the flag.
func (h clashingHooks) Flags(flags *pflag.FlagSet) {
	flags.StringP(h.name, h.shorthand, "", "")
}

// rootPersistentFlags returns the name and shorthand of each persistent flag the
// generated root command declares.
func rootPersistentFlags(t *testing.T) map[string]string {
	t.Helper()
	generateRootCmd(t)

	parsed, err := parser.ParseFile(token.NewFileSet(), rootGenPath, nil, 0)
	require.NoError(t, err)

	literal := func(arg ast.Expr) string {
		lit, ok := arg.(*ast.BasicLit)
		require.True(t, ok, "a persistent flag's name and shorthand must be literals")
		value, err := strconv.Unquote(lit.Value)
		require.NoError(t, err)

		return value
	}

	flags := map[string]string{}
	ast.Inspect(parsed, func(node ast.Node) bool {
		// match rootCmd.PersistentFlags().<Type>Var[P](&target, name, ...)
		call, ok := node.(*ast.CallExpr)
		if !ok {
			return true
		}
		method, ok := call.Fun.(*ast.SelectorExpr)
		if !ok {
			return true
		}
		set, ok := method.X.(*ast.CallExpr)
		if !ok {
			return true
		}
		if of, ok := set.Fun.(*ast.SelectorExpr); !ok || of.Sel.Name != "PersistentFlags" {
			return true
		}
		shorthand := ""
		if strings.HasSuffix(method.Sel.Name, "P") {
			shorthand = literal(call.Args[2])
		}
		flags[literal(call.Args[1])] = shorthand

		return true
	})

	return flags
}

// TestAModuleFlagCannotHideARootFlag covers the flags the install command
// inherits from the generated root command. The root declares them after the
// install command adds the module's flags, because Go runs install_gen.go's init
// first, so AddModuleFlags has to know them. This fails when a flag is added to
// the root command and not to the ones AddModuleFlags reserves.
func TestAModuleFlagCannotHideARootFlag(t *testing.T) {
	flags := rootPersistentFlags(t)
	require.Contains(t, flags, "threeport-config")
	require.Equal(t, "i", flags["control-plane-name"])

	for name, shorthand := range flags {
		_, err := installer.AddModuleFlags(
			clashingHooks{name: name}, pflag.NewFlagSet("install", pflag.ContinueOnError),
		)
		assert.ErrorContains(t, err, "--"+name)

		if shorthand == "" {
			continue
		}
		_, err = installer.AddModuleFlags(
			clashingHooks{name: "module-flag", shorthand: shorthand},
			pflag.NewFlagSet("install", pflag.ContinueOnError),
		)
		assert.ErrorContains(t, err, "-"+shorthand)
	}
}
