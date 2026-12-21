// Package plugincontract checks that a module's tptctl plugin keeps the contract
// the control plane relies on when it installs the module.
package plugincontract

import (
	"encoding/csv"
	"strings"
	"testing"

	"github.com/spf13/cobra"
	"github.com/spf13/pflag"

	api "github.com/threeport/threeport/pkg/api/v0"
	installer "github.com/threeport/threeport/pkg/threeport-installer/v0"
)

// AssertInstallContract checks the plugin's command tree accepts the arguments the
// module install job passes.  The control plane runs each module install as a Job
// from the module's plugin image, with arguments built by
// installer.ModuleInstallArgs and THREEPORT_MODULE_INSTALL_JOB set.  A plugin that
// rejects those arguments, such as one that adds a required flag, only fails when
// an install runs on a child control plane.  This reports it as a failed test
// instead.
//
// The arguments are parsed and validated, but the command's PreRun and Run
// functions are never called, so no cluster or config is needed.
func AssertInstallContract(t testing.TB, root *cobra.Command) {
	t.Helper()

	// the job sets this, and a command may read it when it is set up
	t.Setenv(installer.ModuleInstallJobEnv, "true")

	imageNamespace := "registry.example"
	imageTag := "v0.0.0-contract-test"
	module := &api.ModuleApi{ImageNamespace: &imageNamespace, ImageTag: &imageTag}

	// the job passes a module namespace only when the request names one
	cases := []struct {
		name            string
		moduleNamespace string
	}{
		{"default module namespace", ""},
		{"custom module namespace", "contract-test"},
	}
	for _, c := range cases {
		args := installer.ModuleInstallArgs(module, c.moduleNamespace)
		if err := checkInstallArgs(root, args); err != nil {
			t.Errorf(
				"the install job passes %v (%s) to the plugin, which cannot accept it: %v\n"+
					"The control plane runs this command in the install job, so a flag the job "+
					"does not pass must be optional.  Remove the required marker from the flag, "+
					"and give it a default if the install needs a value.",
				args, c.name, err,
			)
		}
	}
}

// checkInstallArgs resolves the command the arguments name and parses them with
// it, returning the error the job's run would stop on before the command runs.
// The command's flags start from their defaults, as the job starts them, and are
// left as they were found, so a test that ran before this one cannot change the
// result, and this one cannot change a test that runs after it.
func checkInstallArgs(root *cobra.Command, args []string) error {
	command, rest, err := root.Find(args)
	if err != nil {
		return err
	}
	if command == root {
		return &commandNotFoundError{name: args[0]}
	}
	defer saveFlags(command)()

	if err := command.ParseFlags(rest); err != nil {
		return err
	}
	if err := command.ValidateArgs(command.Flags().Args()); err != nil {
		return err
	}
	if err := command.ValidateRequiredFlags(); err != nil {
		return err
	}

	return command.ValidateFlagGroups()
}

// flagState is what parsing can change on one flag.
type flagState struct {
	flag    *pflag.Flag
	value   string
	slice   []string
	changed bool
}

// saveFlags clears every flag of the command to its default, as the install job
// starts it, and returns the function that puts back what the flags held.  A
// required flag is satisfied by being set, and argument validation reads flag
// values, so a flag an earlier test or case parsed on this shared command must not
// count here.  The caller's state is restored afterwards for the same reason.  Map
// valued flags are neither cleared nor restored, as their values cannot be set to
// a given value.
func saveFlags(command *cobra.Command) func() {
	// include the inherited flags, which parsing also sets
	command.InheritedFlags()

	var saved []flagState
	command.Flags().VisitAll(func(flag *pflag.Flag) {
		state := flagState{flag: flag, value: flag.Value.String(), changed: flag.Changed}
		if slice, ok := flag.Value.(pflag.SliceValue); ok {
			state.slice = append([]string(nil), slice.GetSlice()...)
		}
		saved = append(saved, state)

		// start from the default, with the flag not set
		defaults := flagState{flag: flag, value: flag.DefValue}
		if _, ok := flag.Value.(pflag.SliceValue); ok {
			elements, decoded := sliceDefault(flag.DefValue)
			if !decoded {
				// leave the value, rather than reset it to something the flag did not default to
				flag.Changed = false
				return
			}
			defaults.slice = elements
		}
		defaults.apply()
	})

	return func() {
		for _, state := range saved {
			state.apply()
		}
	}
}

// apply sets the flag to the state's value and set state.
func (state flagState) apply() {
	switch value := state.flag.Value.(type) {
	case pflag.SliceValue:
		_ = value.Replace(state.slice)
	default:
		if strings.HasPrefix(state.flag.Value.Type(), "stringTo") {
			break
		}
		_ = value.Set(state.value)
	}
	state.flag.Changed = state.changed
}

// sliceDefault returns the elements of a list flag's default.  pflag writes the
// default as [a,b], with the elements CSV encoded, so an element that holds a
// comma or a quote is quoted.  It reports false for a default it cannot decode.
// A default that is one empty string is written the same as an empty list, so it
// decodes as an empty list.
func sliceDefault(defaultValue string) ([]string, bool) {
	trimmed := strings.TrimSuffix(strings.TrimPrefix(defaultValue, "["), "]")
	if trimmed == "" {
		return []string{}, true
	}

	// read it as pflag does when it sets the flag from a string
	elements, err := csv.NewReader(strings.NewReader(trimmed)).Read()
	if err != nil {
		return nil, false
	}

	return elements, true
}

// commandNotFoundError reports that the plugin has no command for the job's first argument.
type commandNotFoundError struct{ name string }

func (e *commandNotFoundError) Error() string {
	return "the plugin has no " + e.name + " command"
}
