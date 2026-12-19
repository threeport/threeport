// Package plugincontract checks that a module's tptctl plugin keeps the contract
// the control plane relies on when it installs the module.
package plugincontract

import (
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
	for name, moduleNamespace := range map[string]string{
		"default module namespace": "",
		"custom module namespace":  "contract-test",
	} {
		args := installer.ModuleInstallArgs(module, moduleNamespace)
		if err := checkInstallArgs(root, args); err != nil {
			t.Errorf(
				"the install job passes %v (%s) to the plugin, which cannot accept it: %v\n"+
					"The control plane runs this command in the install job, so a flag the job "+
					"does not pass must not be required.  Remove the required flag or give it a default.",
				args, name, err,
			)
		}
	}
}

// checkInstallArgs resolves the command the arguments name and parses them with
// it, returning the error the job's run would stop on before the command runs.
func checkInstallArgs(root *cobra.Command, args []string) error {
	command, rest, err := root.Find(args)
	if err != nil {
		return err
	}
	if command == root {
		return &commandNotFoundError{name: args[0]}
	}

	// forget what an earlier case set, so each case is checked on its own
	resetFlags(command)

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

// resetFlags marks every flag of the command as not set.  A required flag is
// satisfied by being set, so a flag one case set must not satisfy the next.
func resetFlags(command *cobra.Command) {
	command.Flags().VisitAll(func(flag *pflag.Flag) {
		flag.Changed = false
	})
}

// commandNotFoundError reports that the plugin has no command for the job's first argument.
type commandNotFoundError struct{ name string }

func (e *commandNotFoundError) Error() string {
	return "the plugin has no " + e.name + " command"
}
