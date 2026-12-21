package plugincontract

import (
	"fmt"
	"os"
	"strings"
	"testing"

	"github.com/spf13/cobra"
	"github.com/spf13/pflag"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"

	installer "github.com/threeport/threeport/pkg/threeport-installer/v0"
)

// recorder stands in for a test so the failure AssertInstallContract reports can be inspected.
type recorder struct {
	testing.TB
	errors []string
}

func (r *recorder) Errorf(format string, args ...any) {
	r.errors = append(r.errors, fmt.Sprintf(format, args...))
}

// installFlags registers the flags the generated install command has.
func installFlags(command *cobra.Command) {
	flags := command.Flags()
	flags.Bool("debug", false, "")
	flags.StringP("control-plane-image-namespace", "r", "registry.example", "")
	flags.StringP("control-plane-image-tag", "t", "v0.0.0", "")
	flags.String("control-plane-name", "", "")
	flags.String(installer.ModuleNamespaceFlag, "", "")
	flags.String("image-pull-secret-file", "", "")
}

// pluginRoot returns a root command with an install command that has the
// generated flags, then runs customize on the install command.
func pluginRoot(customize func(install *cobra.Command)) *cobra.Command {
	root := &cobra.Command{Use: "plugin"}
	root.PersistentFlags().String("threeport-config", "", "")
	install := &cobra.Command{
		Use:  "install",
		Args: cobra.NoArgs,
		// a run that would need a cluster must never be called
		PreRun: func(*cobra.Command, []string) { panic("PreRun must not be called") },
		Run:    func(*cobra.Command, []string) { panic("Run must not be called") },
	}
	installFlags(install)
	if customize != nil {
		customize(install)
	}
	root.AddCommand(install)

	return root
}

func check(t *testing.T, root *cobra.Command) *recorder {
	t.Helper()
	r := &recorder{TB: t}
	AssertInstallContract(r, root)

	return r
}

// TestAssertInstallContractPassesTheGeneratedFlags covers a plugin that keeps
// the flags the install job passes.
func TestAssertInstallContractPassesTheGeneratedFlags(t *testing.T) {
	assert.Empty(t, check(t, pluginRoot(nil)).errors)
}

// TestAssertInstallContractPassesOptionalFlags covers a module that adds a flag
// of its own with a default, which the job need not pass.
func TestAssertInstallContractPassesOptionalFlags(t *testing.T) {
	root := pluginRoot(func(install *cobra.Command) {
		install.Flags().String("region", "us-east-1", "")
	})
	assert.Empty(t, check(t, root).errors)
}

// TestAssertInstallContractFailsOnARequiredFlag covers a module that adds a
// required flag: the job does not pass it, so the install would fail on a child.
func TestAssertInstallContractFailsOnARequiredFlag(t *testing.T) {
	root := pluginRoot(func(install *cobra.Command) {
		install.Flags().String("region", "", "")
		require.NoError(t, install.MarkFlagRequired("region"))
	})

	r := check(t, root)
	require.NotEmpty(t, r.errors)
	assert.Contains(t, r.errors[0], `required flag(s) "region" not set`)
}

// TestAssertInstallContractFailsOnAMissingFlag covers a plugin that renames a
// flag the job passes.
func TestAssertInstallContractFailsOnAMissingFlag(t *testing.T) {
	root := &cobra.Command{Use: "plugin"}
	install := &cobra.Command{Use: "install", Run: func(*cobra.Command, []string) {}}
	install.Flags().String("control-plane-image-namespace", "", "")
	install.Flags().String("image-tag", "", "")
	install.Flags().String(installer.ModuleNamespaceFlag, "", "")
	root.AddCommand(install)

	r := check(t, root)
	require.NotEmpty(t, r.errors)
	assert.Contains(t, r.errors[0], "unknown flag: --control-plane-image-tag")
}

// TestAssertInstallContractFailsOnAMissingModuleNamespaceFlag covers the
// argument the job passes only when the request names a module namespace.
func TestAssertInstallContractFailsOnAMissingModuleNamespaceFlag(t *testing.T) {
	root := &cobra.Command{Use: "plugin"}
	install := &cobra.Command{Use: "install", Run: func(*cobra.Command, []string) {}}
	install.Flags().String("control-plane-image-namespace", "", "")
	install.Flags().String("control-plane-image-tag", "", "")
	root.AddCommand(install)

	r := check(t, root)
	require.Len(t, r.errors, 1, "only the case that passes a module namespace fails")
	assert.Contains(t, r.errors[0], "custom module namespace")
	assert.Contains(t, r.errors[0], "unknown flag: --"+installer.ModuleNamespaceFlag)
}

// TestAssertInstallContractFailsWithoutAnInstallCommand covers a plugin that has
// no install command.
func TestAssertInstallContractFailsWithoutAnInstallCommand(t *testing.T) {
	r := check(t, &cobra.Command{Use: "plugin"})
	require.NotEmpty(t, r.errors)
	assert.Contains(t, r.errors[0], "install")
}

// TestAssertInstallContractSetsTheInstallJobVariable covers the variable the job
// sets, which a command may read when it is set up.
func TestAssertInstallContractSetsTheInstallJobVariable(t *testing.T) {
	var seen string
	t.Run("check", func(t *testing.T) {
		AssertInstallContract(t, pluginRoot(nil))
		seen = os.Getenv(installer.ModuleInstallJobEnv)
	})
	assert.Equal(t, "true", seen, "the variable is set while the test runs")
	assert.Empty(t, os.Getenv(installer.ModuleInstallJobEnv), "and restored afterwards")
}

// TestAssertInstallContractCasesDoNotShareFlagValues covers the argument
// validation of the install command, which reads flag values: the job passes no
// module namespace in one case, so a value an earlier case parsed must not show.
func TestAssertInstallContractCasesDoNotShareFlagValues(t *testing.T) {
	var seen []string
	root := pluginRoot(func(install *cobra.Command) {
		install.Args = func(command *cobra.Command, _ []string) error {
			seen = append(seen, command.Flag(installer.ModuleNamespaceFlag).Value.String())
			return nil
		}
	})

	// a second run starts from whatever the first left behind
	require.Empty(t, check(t, root).errors)
	require.Empty(t, check(t, root).errors)

	assert.Equal(t, []string{"", "contract-test", "", "contract-test"}, seen)
}

// TestAssertInstallContractLeavesTheCommandAsItFoundIt covers the command a
// module's other tests share: flag values and set state are put back, including
// a flag with a non-empty default and a list flag.
func TestAssertInstallContractLeavesTheCommandAsItFoundIt(t *testing.T) {
	root := pluginRoot(func(install *cobra.Command) {
		install.Flags().StringSlice("label", []string{"a", "b"}, "")
	})
	install, _, err := root.Find([]string{"install"})
	require.NoError(t, err)

	// cobra merges the inherited flags in on first use, which is not a change to a value
	install.InheritedFlags()

	type state struct {
		value   string
		changed bool
	}
	snapshot := func() map[string]state {
		states := map[string]state{}
		install.Flags().VisitAll(func(flag *pflag.Flag) {
			states[flag.Name] = state{value: flag.Value.String(), changed: flag.Changed}
		})
		return states
	}
	before := snapshot()

	require.Empty(t, check(t, root).errors)

	assert.Equal(t, before, snapshot())
	tag, err := install.Flags().GetString("control-plane-image-tag")
	require.NoError(t, err)
	assert.Equal(t, "v0.0.0", tag, "the default is back, not the job's tag")
	labels, err := install.Flags().GetStringSlice("label")
	require.NoError(t, err)
	assert.Equal(t, []string{"a", "b"}, labels)
}

// TestAssertInstallContractTellsTheAuthorToMakeTheFlagOptional covers the advice
// in the failure: a default does not satisfy a required flag, so the message
// must not suggest one alone.
func TestAssertInstallContractTellsTheAuthorToMakeTheFlagOptional(t *testing.T) {
	root := pluginRoot(func(install *cobra.Command) {
		install.Flags().String("region", "us-east-1", "")
		require.NoError(t, install.MarkFlagRequired("region"))
	})

	r := check(t, root)
	require.NotEmpty(t, r.errors, "a default does not satisfy a required flag")
	assert.Contains(t, r.errors[0], "must be optional")
	assert.Contains(t, r.errors[0], "Remove the required marker")
	assert.NotContains(t, r.errors[0], "give it a default.")
}

// TestAssertInstallContractIgnoresFlagsAnEarlierTestSet covers a command shared
// with other tests, one of which parsed a required flag the job never passes.
// The flag is not set in the job, so it must still fail the contract.
func TestAssertInstallContractIgnoresFlagsAnEarlierTestSet(t *testing.T) {
	root := pluginRoot(func(install *cobra.Command) {
		install.Flags().String("region", "", "")
		require.NoError(t, install.MarkFlagRequired("region"))
	})
	install, _, err := root.Find([]string{"install"})
	require.NoError(t, err)
	require.NoError(t, install.ParseFlags([]string{"--region=eu-west-1"}))

	r := check(t, root)
	require.NotEmpty(t, r.errors, "the earlier parse must not satisfy the required flag")
	assert.Contains(t, r.errors[0], `required flag(s) "region" not set`)

	// the earlier test's state is still there for it
	assert.True(t, install.Flags().Lookup("region").Changed)
	region, err := install.Flags().GetString("region")
	require.NoError(t, err)
	assert.Equal(t, "eu-west-1", region)
}

// TestAssertInstallContractIgnoresValuesAnEarlierTestSet covers the same shared
// command with a flag value an earlier test parsed: the job passes no module
// namespace in one case, and argument validation must not see that value.
func TestAssertInstallContractIgnoresValuesAnEarlierTestSet(t *testing.T) {
	var seen []string
	root := pluginRoot(func(install *cobra.Command) {
		install.Flags().StringSlice("label", []string{"a"}, "")
		install.Args = func(command *cobra.Command, _ []string) error {
			labels, err := command.Flags().GetStringSlice("label")
			require.NoError(t, err)
			seen = append(seen, command.Flag(installer.ModuleNamespaceFlag).Value.String()+"|"+strings.Join(labels, ","))
			return nil
		}
	})
	install, _, err := root.Find([]string{"install"})
	require.NoError(t, err)
	require.NoError(t, install.ParseFlags([]string{"--module-namespace=earlier", "--label=x,y"}))

	require.Empty(t, check(t, root).errors)

	assert.Equal(t, []string{"|a", "contract-test|a"}, seen)
	namespace, err := install.Flags().GetString(installer.ModuleNamespaceFlag)
	require.NoError(t, err)
	assert.Equal(t, "earlier", namespace, "the earlier test's value is put back")
	labels, err := install.Flags().GetStringSlice("label")
	require.NoError(t, err)
	assert.Equal(t, []string{"x", "y"}, labels)
}

// TestSliceDefaultDecodesWhatPflagWrites covers the default text of list flags:
// decoding it must give back the elements the flag was declared with, including
// elements that hold the characters pflag quotes.
func TestSliceDefaultDecodesWhatPflagWrites(t *testing.T) {
	defaults := map[string][]string{
		"none":             {},
		"one":              {"a"},
		"two":              {"a", "b"},
		"comma in element": {"a,b"},
		"comma and more":   {"a,b", "c"},
		"quote in element": {`say "hi"`},
		"space":            {"a b", "c"},
	}
	for name, want := range defaults {
		t.Run("StringSlice "+name, func(t *testing.T) {
			flags := pflag.NewFlagSet("test", pflag.ContinueOnError)
			flags.StringSlice("list", want, "")

			got, ok := sliceDefault(flags.Lookup("list").DefValue)
			require.True(t, ok)
			assert.Equal(t, want, got)
		})
		t.Run("StringArray "+name, func(t *testing.T) {
			flags := pflag.NewFlagSet("test", pflag.ContinueOnError)
			flags.StringArray("list", want, "")

			got, ok := sliceDefault(flags.Lookup("list").DefValue)
			require.True(t, ok)
			assert.Equal(t, want, got)
		})
	}

	got, ok := sliceDefault(`["unterminated]`)
	assert.False(t, ok, "a default that cannot be decoded is reported, not guessed at")
	assert.Nil(t, got)
}

// TestAssertInstallContractKeepsACommaInASliceDefault covers an optional list
// flag whose one default element holds a comma: the job starts the command with
// that element, so argument validation must see it after an earlier test parsed
// another value.
func TestAssertInstallContractKeepsACommaInASliceDefault(t *testing.T) {
	var seen [][]string
	root := pluginRoot(func(install *cobra.Command) {
		install.Flags().StringSlice("label", []string{"a,b"}, "")
		install.Flags().StringArray("header", []string{"x,y", `q"r`}, "")
		install.Args = func(command *cobra.Command, _ []string) error {
			labels, err := command.Flags().GetStringSlice("label")
			require.NoError(t, err)
			headers, err := command.Flags().GetStringArray("header")
			require.NoError(t, err)
			seen = append(seen, labels, headers)
			return nil
		}
	})
	install, _, err := root.Find([]string{"install"})
	require.NoError(t, err)
	require.NoError(t, install.ParseFlags([]string{"--label=earlier", "--header=earlier"}))

	require.Empty(t, check(t, root).errors)

	want := [][]string{{"a,b"}, {"x,y", `q"r`}}
	assert.Equal(t, append(append([][]string{}, want...), want...), seen, "both cases start from the declared defaults")
	labels, err := install.Flags().GetStringSlice("label")
	require.NoError(t, err)
	assert.Equal(t, []string{"earlier"}, labels, "the earlier test's value is put back")
}
