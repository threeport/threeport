package v0

import (
	"context"
	"os"
	"path/filepath"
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

	util "github.com/threeport/threeport/pkg/util/v0"
)

// widgetInputs is the install config of the module these tests use.
type widgetInputs struct {
	Region   string   `json:"region"`
	Replicas int      `json:"replicas"`
	Tags     []string `json:"tags"`
	Verbose  int      `json:"verbose"`
}

// widgetInputsHooks give the module a config with defaults and two flags.
type widgetInputsHooks struct {
	ModuleInstallHooksBase
	config *widgetInputs
	// shortRegion adds a shorthand to the region flag
	shortRegion string
}

func newWidgetInputsHooks() *widgetInputsHooks {
	return &widgetInputsHooks{config: &widgetInputs{Region: "us-east-1", Replicas: 2}}
}

func (h *widgetInputsHooks) Config() any { return h.config }

// Flags use a literal default, as a module author would.  The default must not
// override the file's value.
func (h *widgetInputsHooks) Flags(flags *pflag.FlagSet) {
	flags.StringVarP(&h.config.Region, "region", h.shortRegion, "us-east-1", "region")
	flags.IntVar(&h.config.Replicas, "replicas", 2, "replicas")
	flags.StringSliceVar(&h.config.Tags, "tags", h.config.Tags, "tags")
	flags.CountVarP(&h.config.Verbose, "verbose", "v", "verbosity")
}

// loadWidgetInputs runs the flags and the file the way the install command
// does: the flags are parsed first.
func loadWidgetInputs(t *testing.T, hooks *widgetInputsHooks, file string, args ...string) (*widgetInputs, error) {
	t.Helper()

	flags := pflag.NewFlagSet("install", pflag.ContinueOnError)
	moduleFlags, err := AddModuleFlags(hooks, flags)
	require.NoError(t, err)
	require.NoError(t, flags.Parse(args))

	config, err := LoadModuleInstallInputs(hooks, file, moduleFlags)
	if err != nil {
		return nil, err
	}

	return config.(*widgetInputs), nil
}

func writeInputsFile(t *testing.T, contents string) string {
	t.Helper()

	path := filepath.Join(t.TempDir(), "install-config.yaml")
	require.NoError(t, os.WriteFile(path, []byte(contents), 0600))

	return path
}

func TestInstallInputsComeFromTheModulesDefaults(t *testing.T) {
	config, err := loadWidgetInputs(t, newWidgetInputsHooks(), "")

	require.NoError(t, err)
	assert.Equal(t, &widgetInputs{Region: "us-east-1", Replicas: 2}, config)
}

func TestInstallInputsFromTheFileReplaceTheDefaults(t *testing.T) {
	path := writeInputsFile(t, "region: eu-west-1\ntags: [a, b]\n")

	config, err := loadWidgetInputs(t, newWidgetInputsHooks(), path)

	require.NoError(t, err)
	// replicas is not in the file, so it keeps its default
	assert.Equal(t, &widgetInputs{Region: "eu-west-1", Replicas: 2, Tags: []string{"a", "b"}}, config)
}

func TestInstallInputsFromFlagsOverrideTheFile(t *testing.T) {
	path := writeInputsFile(t, "region: eu-west-1\nreplicas: 5\n")

	config, err := loadWidgetInputs(t, newWidgetInputsHooks(), path, "--replicas", "9")

	require.NoError(t, err)
	assert.Equal(t, 9, config.Replicas, "the flag wins over the file")
	assert.Equal(t, "eu-west-1", config.Region, "a flag that was not set leaves the file's value, not the flag's default")
}

// TestAFlagSetToItsDefaultStillOverridesTheFile checks "the user set it" is
// what counts, not whether the value differs from the default.
func TestAFlagSetToItsDefaultStillOverridesTheFile(t *testing.T) {
	path := writeInputsFile(t, "region: eu-west-1\n")

	config, err := loadWidgetInputs(t, newWidgetInputsHooks(), path, "--region", "us-east-1")

	require.NoError(t, err)
	assert.Equal(t, "us-east-1", config.Region)
}

func TestInstallInputsFlagsWorkWithoutAFile(t *testing.T) {
	config, err := loadWidgetInputs(t, newWidgetInputsHooks(), "", "--region", "ap-south-1")

	require.NoError(t, err)
	assert.Equal(t, "ap-south-1", config.Region)
}

// TestACountFlagIsTheUsersCountWhateverTheFileSays covers a count flag, which
// adds one to the value it has each time it is set.  The flag's value is the
// count of the flags the user passed, and not that added to the file's value or
// to itself.
func TestACountFlagIsTheUsersCountWhateverTheFileSays(t *testing.T) {
	withFive := writeInputsFile(t, "verbose: 5\n")
	without := writeInputsFile(t, "region: eu-west-1\n")

	for name, tc := range map[string]struct {
		file string
		args []string
		want int
	}{
		"flag, no file":                {"", []string{"--verbose"}, 1},
		"flag, file omits it":          {without, []string{"--verbose"}, 1},
		"flag, file sets it":           {withFive, []string{"--verbose"}, 1},
		"repeated flag, file sets it":  {withFive, []string{"-vvv"}, 3},
		"explicit value, file sets it": {withFive, []string{"--verbose=2"}, 2},
		"no flag, file sets it":        {withFive, nil, 5},
		"no flag, no file":             {"", nil, 0},
	} {
		t.Run(name, func(t *testing.T) {
			config, err := loadWidgetInputs(t, newWidgetInputsHooks(), tc.file, tc.args...)

			require.NoError(t, err)
			assert.Equal(t, tc.want, config.Verbose)
		})
	}
}

// TestAListFlagReplacesTheFilesList covers a list flag, which adds to a list
// that was already set.  The flag's list is the user's, and not added to the
// file's or to itself.
func TestAListFlagReplacesTheFilesList(t *testing.T) {
	withTags := writeInputsFile(t, "tags: [x, z]\n")
	without := writeInputsFile(t, "region: eu-west-1\n")

	for name, tc := range map[string]struct {
		file string
		args []string
		want []string
	}{
		"flag, no file":         {"", []string{"--tags", "a"}, []string{"a"}},
		"flag, file omits it":   {without, []string{"--tags", "a"}, []string{"a"}},
		"flag, file sets it":    {withTags, []string{"--tags", "a"}, []string{"a"}},
		"repeated flag":         {withTags, []string{"--tags", "a", "--tags", "b,c"}, []string{"a", "b", "c"}},
		"no flag, file sets it": {withTags, nil, []string{"x", "z"}},
	} {
		t.Run(name, func(t *testing.T) {
			config, err := loadWidgetInputs(t, newWidgetInputsHooks(), tc.file, tc.args...)

			require.NoError(t, err)
			assert.Equal(t, tc.want, config.Tags)
		})
	}
}

// TestAnInvalidFlagValueIsReportedWhenTheConfigIsLoaded covers a value the flag
// can't hold.  Parsing only records it, so the error comes from loading, before
// the install changes anything.
func TestAnInvalidFlagValueIsReportedWhenTheConfigIsLoaded(t *testing.T) {
	_, err := loadWidgetInputs(t, newWidgetInputsHooks(), "", "--replicas", "many")

	require.Error(t, err)
	assert.Contains(t, err.Error(), "--replicas")
	assert.Contains(t, err.Error(), "many")
}

// TestLoadingTwiceDoesNotApplyTheFlagsTwice covers a caller that loads again:
// a flag's list is the same as after the first load.
func TestLoadingTwiceDoesNotApplyTheFlagsTwice(t *testing.T) {
	hooks := newWidgetInputsHooks()
	flags := pflag.NewFlagSet("install", pflag.ContinueOnError)
	moduleFlags, err := AddModuleFlags(hooks, flags)
	require.NoError(t, err)
	require.NoError(t, flags.Parse([]string{"--tags", "a", "-v"}))

	for range 2 {
		config, err := LoadModuleInstallInputs(hooks, "", moduleFlags)
		require.NoError(t, err)
		assert.Equal(t, []string{"a"}, config.(*widgetInputs).Tags)
		assert.Equal(t, 1, config.(*widgetInputs).Verbose)
	}
}

func TestAnUnknownFieldInTheFileIsAnError(t *testing.T) {
	path := writeInputsFile(t, "regoin: eu-west-1\n")

	_, err := loadWidgetInputs(t, newWidgetInputsHooks(), path)

	require.Error(t, err)
	assert.Contains(t, err.Error(), "regoin")
}

func TestAMissingFileIsAnError(t *testing.T) {
	_, err := loadWidgetInputs(t, newWidgetInputsHooks(), filepath.Join(t.TempDir(), "absent.yaml"))

	require.Error(t, err)
	assert.Contains(t, err.Error(), "failed to read install config file")
}

// TestAModuleWithoutAnInstallConfigRejectsTheFile checks the base hooks, which
// return no config, refuse the file and give back no config without one.
func TestAModuleWithoutAnInstallConfigRejectsTheFile(t *testing.T) {
	hooks := &ModuleInstallHooksBase{}

	config, err := LoadModuleInstallInputs(hooks, "", nil)
	require.NoError(t, err)
	assert.Nil(t, config)

	_, err = LoadModuleInstallInputs(hooks, writeInputsFile(t, "region: x\n"), nil)
	require.Error(t, err)
	assert.Contains(t, err.Error(), "no install config")
}

// TestTheInstallJobIgnoresAFileTheModuleNoLongerHasAConfigFor covers the install
// job of a module that dropped its install config: the job passes the stored one,
// and rejecting it would fail the install that removes it.
func TestTheInstallJobIgnoresAFileTheModuleNoLongerHasAConfigFor(t *testing.T) {
	t.Setenv(ModuleInstallJobEnv, "true")

	config, err := LoadModuleInstallInputs(&ModuleInstallHooksBase{}, writeInputsFile(t, "token: old\n"), nil)

	require.NoError(t, err)
	assert.Nil(t, config)
}

func TestAModuleWithoutAnInstallConfigRejectsItsOwnFlags(t *testing.T) {
	hooks := &flagsOnlyHooks{}
	flags := pflag.NewFlagSet("install", pflag.ContinueOnError)
	moduleFlags, err := AddModuleFlags(hooks, flags)
	require.NoError(t, err)
	require.NoError(t, flags.Parse([]string{"--orphan", "x"}))

	_, err = LoadModuleInstallInputs(hooks, "", moduleFlags)

	require.Error(t, err)
	assert.Contains(t, err.Error(), "no install config")
}

type flagsOnlyHooks struct{ ModuleInstallHooksBase }

func (flagsOnlyHooks) Flags(flags *pflag.FlagSet) { flags.String("orphan", "", "") }

// badConfigHooks return a config that isn't a pointer to a struct.
type badConfigHooks struct {
	ModuleInstallHooksBase
	config any
}

func (h badConfigHooks) Config() any { return h.config }

func TestAConfigThatIsNotAPointerToAStructIsAnError(t *testing.T) {
	var nilConfig *widgetInputs
	for name, config := range map[string]any{
		"a struct":              widgetInputs{},
		"a nil":                 nilConfig,
		"a map":                 map[string]string{},
		"a pointer to a string": new(string),
	} {
		t.Run(name, func(t *testing.T) {
			_, err := LoadModuleInstallInputs(badConfigHooks{config: config}, "", nil)

			require.Error(t, err)
			assert.Contains(t, err.Error(), "non-nil pointer to a struct")
		})
	}
}

func TestAModuleFlagCannotTakeAnInstallCommandFlagsName(t *testing.T) {
	flags := pflag.NewFlagSet("install", pflag.ContinueOnError)
	flags.Bool("region", false, "an install command flag")

	_, err := AddModuleFlags(newWidgetInputsHooks(), flags)

	require.Error(t, err)
	assert.Contains(t, err.Error(), "--region")
}

func TestAModuleFlagCannotTakeAnInstallCommandFlagsShorthand(t *testing.T) {
	flags := pflag.NewFlagSet("install", pflag.ContinueOnError)
	flags.BoolP("debug", "r", false, "an install command flag")
	hooks := newWidgetInputsHooks()
	hooks.shortRegion = "r"

	_, err := AddModuleFlags(hooks, flags)

	require.Error(t, err)
	assert.Contains(t, err.Error(), "-r")
}

// TestAModuleFlagCannotHideAFlagTheInstallCommandInherits runs a module's flags
// under a root command that declares its persistent flags afterwards, as the
// generated plugin does. A module flag named threeport-config would take the
// value meant for the root's, and the install would connect to the control
// plane in the default config.
func TestAModuleFlagCannotHideAFlagTheInstallCommandInherits(t *testing.T) {
	for _, tc := range []struct{ name, shorthand, want string }{
		{"threeport-config", "", "--threeport-config"},
		{"provider-config", "", "--provider-config"},
		{"control-plane-name", "", "--control-plane-name"},
		{"help", "", "--help"},
		{"interval", "i", "-i"},
		{"host", "h", "-h"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			flags := pflag.NewFlagSet("install", pflag.ContinueOnError)

			_, err := AddModuleFlags(oneFlagHooks{name: tc.name, shorthand: tc.shorthand}, flags)

			require.Error(t, err)
			assert.Contains(t, err.Error(), tc.want)
			assert.False(t, flags.HasFlags(), "a refused flag must not be added")
		})
	}
}

// oneFlagHooks add one flag.
type oneFlagHooks struct {
	ModuleInstallHooksBase
	name, shorthand string
}

func (h oneFlagHooks) Flags(flags *pflag.FlagSet) { flags.StringP(h.name, h.shorthand, "", "") }

// TestResettingAFlagIsNotTheUserSettingIt covers what the generated plugin
// contract test does to every flag of the install command: it sets the default
// and marks the flag as not set. A flag reset that way was not passed, and
// parsing it afterwards gives only what was parsed.
func TestResettingAFlagIsNotTheUserSettingIt(t *testing.T) {
	hooks := newWidgetInputsHooks()
	flags := pflag.NewFlagSet("install", pflag.ContinueOnError)
	moduleFlags, err := AddModuleFlags(hooks, flags)
	require.NoError(t, err)

	for range 2 {
		flags.VisitAll(func(flag *pflag.Flag) {
			require.NoError(t, flag.Value.Set(flag.DefValue))
			flag.Changed = false
		})
	}
	assert.False(t, moduleFlags.Changed())

	require.NoError(t, flags.Parse([]string{"--tags", "a", "--tags", "b"}))
	config, err := LoadModuleInstallInputs(hooks, "", moduleFlags)
	require.NoError(t, err)
	assert.Equal(t, &widgetInputs{Region: "us-east-1", Replicas: 2, Tags: []string{"a", "b"}}, config)
}

func TestModuleFlagsReportWhetherTheUserSetAny(t *testing.T) {
	flags := pflag.NewFlagSet("install", pflag.ContinueOnError)
	moduleFlags, err := AddModuleFlags(newWidgetInputsHooks(), flags)
	require.NoError(t, err)
	require.NoError(t, flags.Parse(nil))
	assert.False(t, moduleFlags.Changed())

	flags = pflag.NewFlagSet("install", pflag.ContinueOnError)
	moduleFlags, err = AddModuleFlags(newWidgetInputsHooks(), flags)
	require.NoError(t, err)
	require.NoError(t, flags.Parse([]string{"--replicas", "3"}))
	assert.True(t, moduleFlags.Changed())
}

func inputsSecretMapper() meta.RESTMapper {
	mapper := meta.NewDefaultRESTMapper([]schema.GroupVersion{{Version: "v1"}})
	mapper.Add(schema.GroupVersionKind{Version: "v1", Kind: "Secret"}, meta.RESTScopeNamespace)

	return mapper
}

func TestTheInstallConfigIsStoredInTheControlPlanesNamespace(t *testing.T) {
	kubeClient := dynamicfake.NewSimpleDynamicClient(runtime.NewScheme())
	config := &widgetInputs{Region: "eu-west-1", Replicas: 4}

	require.NoError(t, StoreModuleInstallInputs(
		kubeClient, inputsSecretMapper(), "threeport-control-plane", "widget", config,
	))

	secret, err := kubeClient.Resource(secretsResource).Namespace("threeport-control-plane").
		Get(context.TODO(), "threeport-widget-install-config", metav1.GetOptions{})
	require.NoError(t, err)

	data, found, err := unstructured.NestedString(secret.Object, "data", "config.yaml")
	require.NoError(t, err)
	require.True(t, found)
	decoded, err := util.Base64Decode(data)
	require.NoError(t, err)
	var stored widgetInputs
	require.NoError(t, yaml.Unmarshal([]byte(decoded), &stored))
	assert.Equal(t, *config, stored)

	// a job's cleanup deletes every Secret with this label, and this one
	// outlives the job
	assert.NotContains(t, secret.GetLabels(), moduleInstallLabel)
}

// TestReinstallingReplacesTheStoredInstallConfig checks a second install
// updates the Secret instead of failing because it exists.
func TestReinstallingReplacesTheStoredInstallConfig(t *testing.T) {
	kubeClient := dynamicfake.NewSimpleDynamicClient(runtime.NewScheme())

	require.NoError(t, StoreModuleInstallInputs(
		kubeClient, inputsSecretMapper(), "ns", "widget", &widgetInputs{Region: "one"},
	))
	require.NoError(t, StoreModuleInstallInputs(
		kubeClient, inputsSecretMapper(), "ns", "widget", &widgetInputs{Region: "two"},
	))

	secret, err := kubeClient.Resource(secretsResource).Namespace("ns").
		Get(context.TODO(), ModuleInputsSecretName("widget"), metav1.GetOptions{})
	require.NoError(t, err)
	data, _, _ := unstructured.NestedString(secret.Object, "data", ModuleInputsKey)
	decoded, err := util.Base64Decode(data)
	require.NoError(t, err)
	assert.Contains(t, decoded, "two")
}

// TestDeletingTheStoredInstallConfigRemovesOnlyThatModules checks the Secret of
// one module in one namespace is removed, and that there being none is no error.
func TestDeletingTheStoredInstallConfigRemovesOnlyThatModules(t *testing.T) {
	kubeClient := dynamicfake.NewSimpleDynamicClient(runtime.NewScheme())
	mapper := inputsSecretMapper()
	require.NoError(t, StoreModuleInstallInputs(kubeClient, mapper, "ns", "widget", &widgetInputs{Region: "one"}))
	require.NoError(t, StoreModuleInstallInputs(kubeClient, mapper, "ns", "gadget", &widgetInputs{Region: "two"}))
	require.NoError(t, StoreModuleInstallInputs(kubeClient, mapper, "other", "widget", &widgetInputs{Region: "three"}))

	require.NoError(t, DeleteModuleInstallInputs(kubeClient, "ns", "widget"))
	require.NoError(t, DeleteModuleInstallInputs(kubeClient, "ns", "widget"), "a Secret already gone is not an error")

	for _, want := range []struct {
		namespace, module string
		stored            bool
	}{
		{"ns", "widget", false},
		{"ns", "gadget", true},
		{"other", "widget", true},
	} {
		stored, err := ModuleInputsStored(kubeClient, want.namespace, want.module)
		require.NoError(t, err)
		assert.Equal(t, want.stored, stored, "%s in %s", want.module, want.namespace)
	}
}

// TestModuleInputsStoredReportsTheSecret checks the install job's question: is
// there a stored install config for this module in this namespace.
func TestModuleInputsStoredReportsTheSecret(t *testing.T) {
	kubeClient := dynamicfake.NewSimpleDynamicClient(runtime.NewScheme())

	stored, err := ModuleInputsStored(kubeClient, "ns", "widget")
	require.NoError(t, err)
	assert.False(t, stored)

	require.NoError(t, StoreModuleInstallInputs(
		kubeClient, inputsSecretMapper(), "ns", "widget", &widgetInputs{Region: "one"},
	))

	stored, err = ModuleInputsStored(kubeClient, "ns", "widget")
	require.NoError(t, err)
	assert.True(t, stored)

	stored, err = ModuleInputsStored(kubeClient, "ns", "gadget")
	require.NoError(t, err)
	assert.False(t, stored, "another module's config is not this module's")

	stored, err = ModuleInputsStored(kubeClient, "other", "widget")
	require.NoError(t, err)
	assert.False(t, stored, "another namespace's config is not this one's")
}

// TestModuleInstallInputsAreCopiedToTheReplacementNamespace checks a blue-green
// upgrade carries each module's install config, and only those, into the new
// control plane's namespace.
func TestModuleInstallInputsAreCopiedToTheReplacementNamespace(t *testing.T) {
	kubeClient := newSecretListingClient()
	mapper := inputsSecretMapper()
	require.NoError(t, StoreModuleInstallInputs(kubeClient, mapper, "old", "widget", &widgetInputs{Region: "one"}))
	require.NoError(t, StoreModuleInstallInputs(kubeClient, mapper, "old", "gadget", &widgetInputs{Region: "two"}))
	unrelated := &unstructured.Unstructured{Object: map[string]interface{}{
		"apiVersion": "v1",
		"kind":       "Secret",
		"metadata":   map[string]interface{}{"name": "encryption-key", "namespace": "old"},
		"data":       map[string]interface{}{"key": util.Base64Encode("value")},
	}}
	_, err := kubeClient.Resource(secretsResource).Namespace("old").Create(context.TODO(), unrelated, metav1.CreateOptions{})
	require.NoError(t, err)

	require.NoError(t, CopyModuleInstallInputs(kubeClient, mapper, "old", "new"))

	for name, region := range map[string]string{"widget": "one", "gadget": "two"} {
		secret, err := kubeClient.Resource(secretsResource).Namespace("new").
			Get(context.TODO(), ModuleInputsSecretName(name), metav1.GetOptions{})
		require.NoError(t, err)
		assert.Equal(t, name, secret.GetLabels()[moduleInputsLabel], "the label that marks a stored config is kept")
		data, _, _ := unstructured.NestedString(secret.Object, "data", ModuleInputsKey)
		decoded, err := util.Base64Decode(data)
		require.NoError(t, err)
		assert.Contains(t, decoded, region)
	}
	_, err = kubeClient.Resource(secretsResource).Namespace("new").
		Get(context.TODO(), "encryption-key", metav1.GetOptions{})
	assert.Error(t, err, "only the install configs are copied")
}

// TestCopyingInstallInputsFromANamespaceWithNoneIsNotAnError covers a control
// plane none of whose modules has an install config.
func TestCopyingInstallInputsFromANamespaceWithNoneIsNotAnError(t *testing.T) {
	kubeClient := newSecretListingClient()

	require.NoError(t, CopyModuleInstallInputs(kubeClient, inputsSecretMapper(), "old", "new"))
}

// newSecretListingClient returns a fake cluster that can list Secrets, which the
// fake dynamic client needs told about.
func newSecretListingClient() *dynamicfake.FakeDynamicClient {
	return dynamicfake.NewSimpleDynamicClientWithCustomListKinds(
		runtime.NewScheme(),
		map[schema.GroupVersionResource]string{secretsResource: "SecretList"},
	)
}
