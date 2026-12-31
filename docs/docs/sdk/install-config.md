# Install Config

A module can take inputs at install time: a region, a replica count, a token.
The module declares them as an install config, and an operator supplies them in
a file or with flags when installing the module.

The install config is how a module gets its inputs without the install command
prompting or reading local paths, so the control plane can install the module
without a person present. Don't make a required input a flag that only works
on one machine.

An install config is part of the [install hooks](install-hooks.md). A module with
no `Config` hook has no install config.

## Declare an Install Config

Return a pointer to a struct from the `Config` hook. Fill the struct with the
module's defaults. Add a `json` tag to each field: the tags are the field names
in the install config file.

```go
type InstallConfig struct {
	Region   string `json:"region"`
	Replicas int    `json:"replicas"`
	Token    string `json:"token"`
}

type widgetHooks struct {
	installer.ModuleInstallHooksBase
	config *InstallConfig
}

func NewInstallHooks() installer.ModuleInstallHooks {
	return &widgetHooks{config: &InstallConfig{Region: "us-east-1", Replicas: 1}}
}

// Config must return the same struct each time it is called.
func (h *widgetHooks) Config() any {
	return h.config
}
```

Add flags in the `Flags` hook if you want some fields settable on the command
line. A flag sets a field of the struct `Config` returns:

```go
func (h *widgetHooks) Flags(flags *pflag.FlagSet) {
	flags.StringVar(&h.config.Region, "region", h.config.Region, "Region the module runs in.")
	flags.IntVar(&h.config.Replicas, "replicas", h.config.Replicas, "Replicas of the module API.")
}
```

A module flag can't have the name or shorthand of a flag the install command
already has. That includes the flags every plugin command has:
`--threeport-config`, `--provider-config`, `-i`/`--control-plane-name` and
`-h`/`--help`. The plugin stops with an error if one does.

Check the config in the `Validate` hook. It gets the filled config in
`ctx.InstallConfig`:

```go
func (h *widgetHooks) Validate(ctx *installer.ModuleInstallContext) error {
	config := ctx.InstallConfig.(*InstallConfig)
	if config.Token == "" {
		return fmt.Errorf("token is required")
	}

	return nil
}
```

`Validate` runs before the installer changes anything in the cluster, so an
install that fails validation leaves the cluster as it was.

## Install with a Config File

The install config file is YAML. Its keys are the `json` tags of the struct:

```yaml
region: eu-west-1
token: s3cret
```

Pass it with `--install-config`:

```bash
tptctl widget install --install-config widget-install.yaml
```

A key the struct doesn't have is an error, so a misspelled key doesn't go
unnoticed. A module with no install config rejects `--install-config`.

## Where Values Come From

Each field takes the first of these that sets it:

1. A module flag the operator passed.
2. The install config file.
3. The default the module put in the struct.

A flag overrides the file whenever it is passed, even if it is passed with its
default value. A field that neither the file nor a flag sets keeps its default,
so flag defaults in `Flags` should be the field's own value, as above.

A flag's value is what the operator passed, and it isn't combined with the
file's. A list flag such as `--tags a --tags b` gives `[a, b]` and replaces the
file's list, and `-vvv` on a count flag gives 3 even when the file sets 5.

The flags are written into the config after the file is read, so a value a flag
can't hold, such as `--replicas many`, is reported when the config is loaded.
That is before the installer changes anything in the cluster.

## Where the Install Config Is Kept

After a direct install, the installer stores the install config in the control
plane's namespace, in the Secret `threeport-<module>-install-config`, under the
key `config.yaml`. `<module>` is the module name in kebab case. A later install
of the module replaces the Secret. A module with no install config has none.

If a later version of the module has no install config, because its `Config` hook
is gone or returns nil, installing that version removes the Secret. This is the
last step of the install, so an install that fails leaves the Secret as it was.
Rolling back to a version with an install config starts from that version's
defaults, so pass the config again.

The module's [uninstall](uninstall.md) gives this config to the uninstall hooks,
and deletes the Secret when they have run. A key the struct no longer has is
ignored there, so a newer plugin can uninstall what an older one installed.

The Secret holds every field of the config, including secrets like a token.
Control who can read Secrets in the control plane's namespace accordingly.

## Install on a Child Control Plane

An install on a child, with `--child-control-plane-name`, is run by the parent's
control plane in an install job in the child's namespace. `--install-config` and
module flags work with it:

1. The command stages the install config in the child's control plane namespace,
   in a Secret of its own, before it records the request. The Secret is named
   for an ID that is new to each attempt, and the request carries the ID as a
   trailing `inputs=<id>` token. A request refused because another install is
   pending stages nothing.
2. The install job mounts the config and runs the plugin with `--install-config`
   pointing at it. A job uses the config the ID in its request names, or else the
   config the module last installed with, which is the Secret a direct install
   writes. A module with neither gets a job with the same arguments as before, so
   plugins built before install configs still run.
3. When the install succeeds, the plugin stores the config as the module's install
   config, and the control plane removes the staged Secret. If the controller
   gives up on the install, it removes the staged Secret and the module's install
   config stays as it was.

A job left over from an earlier install of the same image, such as a repair,
doesn't complete a request that staged a config. Each job records which staged
config it mounted, so the control plane replaces a job that ran another config
and runs the request.

Because the ID is new to each attempt and the request the API records carries
it, a job mounts a staged config only if the API recorded its request. Two
installs of the same module that race for the child can't mix their configs: the
API server accepts one, and the one it refuses removes its own staged config. A
config an attempt staged and never recorded, because the command was interrupted
or its update didn't reach the server, has an ID no request carries, so no later
install mounts it. It stays until the child is deleted.

Without a file or flags, the install starts from the config the module already
has. A module with none gets the module's defaults, which the module's `Validate`
hook may refuse. The install job, not the command, reports that, so check the
job's logs if a delegated install fails.

The module's install config stays after the install, so repairing a module's
install on the child, which runs the install job again, starts from it. A
blue-green upgrade of a child copies each module's install config Secret into the
new control plane namespace. It doesn't copy a staged Secret, which only lives
while its request does.

If the child has a stored config and the new version of the module has no install
config, the job still passes `--install-config`. The plugin ignores the file when
it runs in the install job, and removes the stored config once the install
succeeds.

A plugin built before install configs doesn't have `--install-config`. If a child
has a stored config and that module is rolled back to such a plugin, the install
job fails on the unknown flag.
