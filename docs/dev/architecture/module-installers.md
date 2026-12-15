# Threeport Module Installers

A module installer deploys a module's components into a running Threeport
control plane and removes them again. Every module gets its installer from the
Threeport SDK, as generated code in the module repo that calls library code in
threeport/threeport.

This document describes the target architecture for module installers. Parts
of it are not built yet. [Current State](#current-state) describes what the
SDK generates today and how modules have drifted from it, and
[Migration](#migration) lists what changes. For the module system that
installers are part of, see [Threeport Modules](modules.md).

These ADRs record the decisions behind this architecture:

* [ADR 0007: Generate the Module Install Command as Boilerplate](adrs/0007-generate-install-command-as-boilerplate.md)
* [ADR 0008: Extend Module Installers with Hooks](adrs/0008-extend-module-installers-with-hooks.md)
* [ADR 0009: Module Installs Run Unattended](adrs/0009-module-installs-run-unattended.md)
* [ADR 0010: Generate a Module Uninstall](adrs/0010-generate-module-uninstall.md)
* [ADR 0011: One Meaning for the Control Plane Name Flag](adrs/0011-one-meaning-for-control-plane-name-flag.md)
* [ADR 0012: Check Modules for SDK Drift in CI](adrs/0012-check-modules-for-sdk-drift.md)

## Contents

* [Context](#context)
* [Terms](#terms)
* [Current State](#current-state)
  * [What the SDK Generates](#what-the-sdk-generates)
  * [How Modules Drifted](#how-modules-drifted)
* [System Overview](#system-overview)
* [Install Command](#install-command)
  * [Standard Flags](#standard-flags)
  * [Plugin Root Command](#plugin-root-command)
* [Installer](#installer)
* [Install Hooks](#install-hooks)
  * [Example: The Qleet Module](#example-the-qleet-module)
* [Install Config](#install-config)
* [Install Job and the Plugin Contract](#install-job-and-the-plugin-contract)
* [Uninstall](#uninstall)
* [Keeping Modules Current](#keeping-modules-current)
* [Migration](#migration)
* [Open Questions](#open-questions)
* [Code Map](#code-map)

## Context

Modules are developed in their own repos, often by different teams, and are
installed into control planes those teams don't run. A module installer has
to meet three requirements at once:

* **The same for every module.** The control plane runs module installs
  itself, without a person present: on a child control plane, when a child is
  copied in a blue-green upgrade, and when a module's API deployment goes
  missing. It can only do that if every module's install works the same way.
* **Extensible.** Some modules need more than the standard components. The
  Qleet module, for example, installs an API gateway, external-dns and cloud
  resources, and seeds default objects after the module API is up.
* **Kept current by the SDK.** The installer issues certificates, copies
  secrets, admits the module to the control plane database and claims a
  namespace. Core Threeport changes these over time, and each fix has to reach
  every module when it regenerates.

Today the SDK meets the first and third requirements only for modules that
need nothing extra, and only for the parts of the install that it regenerates.
[Current State](#current-state) shows how that has played out.

## Terms

| Term | Meaning |
|---|---|
| Plugin | The module's `tptctl` plugin binary, `tptctl <module>`. It holds the install and uninstall commands. |
| Plugin image | The container image that holds the plugin binary, `<image namespace>/threeport-<module>-plugin:<tag>`. |
| Install command | `tptctl <module> install`: reads flags and config, connects to the control plane and runs the installer. |
| Installer | The generated Go package `pkg/installer/v0` that deploys the module's components. |
| Direct install | An install the plugin runs itself, for example from a workstation. |
| Delegated install | An install that the plugin records on a child control plane, which the parent's control plane controller then runs as an install job. |
| Install job | A Kubernetes Job that the control plane controller runs from the plugin image to install a module. |
| Install hooks | Module code that the generated installer calls at fixed points. The only place a module adds to its install. |
| Install config | Module-specific install inputs, read from a YAML file and stored in the control plane for later installs. |
| Plugin contract | What a plugin image must provide so that the control plane can run its install. |

## Current State

### What the SDK Generates

| Piece | Path in the module repo | Kind | What it does |
|---|---|---|---|
| Installer | `pkg/installer/v0/installer_gen.go` | Boilerplate | Creates the module namespace with an owner label, and refuses a namespace another control plane owns. Admits the module to the control plane database with a network policy. Copies secrets, issues certificates, and deploys the module API (with the database migrator) and controllers with replicas by tier, anti-affinity and disruption budgets. Waits for the module API to answer. |
| Install command | `cmd/<module>/cmd/install.go` | Scaffolding | Defines the standard flags, hands an install for a child control plane to the control plane (`InstallThroughController`) and runs the installer. |
| Plugin root command | `cmd/<module>/cmd/root.go` | Scaffolding | Persistent flags, config loading and the command context. |
| Build targets | `magefiles/magefile_gen.go` | Boilerplate | Builds the plugin binary and the plugin image along with the other images. |
| Uninstall | None | | Neither the SDK nor `tptctl` removes a module. `pkg/threeport-installer/v0` has an `UninstallModule` function, but nothing calls it. |

There are two install paths:

* **Direct.** `tptctl <module> install` gets a Kubernetes client for the
  control plane's cluster and runs the installer.
* **Delegated.** `tptctl <module> install --control-plane-name <child>`,
  run against a parent, records an install request on the child's
  `ControlPlaneInstance`. The parent's control plane controller then runs an
  install job from the plugin image (`pkg/threeport-installer/v0/module_install.go`).
  The same job runs when a child is copied in a blue-green upgrade, and when
  the control plane controller finds a module whose API deployment is missing.

The install job passes the plugin only the image namespace, the image tag and,
when it isn't the default, the module namespace. Nothing documents or checks
that a plugin accepts those arguments.

### How Modules Drifted

Each module's installer has moved away from what the SDK generates, in
different directions:

* **Scaffolding frozen at different SDK versions.** Child control plane
  installs, the `--module-namespace` flag and a fix to the pre-run function
  were all added to the install command template after modules had scaffolded
  it. Some modules have none of them. One module fixed the pre-run bug by
  hand on the day the SDK fixed it, because the SDK's fix couldn't reach it.
* **The same fix written four times.** A plugin has to call
  `kube.AuthenticateToGkeAsOperator()` to reach a GKE cluster with the
  credentials of the person running it, and must not call it inside the install
  job. `root.go` is scaffolding, so each of the four modules added the call by
  hand. Two of them skip it in the install job and two don't.
* **Forked installers.** A module that needs extra install steps has no way to
  add them. The Qleet module lists `installer_gen.go` under `ExcludeFiles` in
  its SDK config and maintains its own copy. The copy still says "generated -
  do not edit", and core fixes reach it only when someone ports them by hand.
* **Installs that need a person.** The Qleet install command requires local
  certificate and key file paths, so the install job can't run it.
* **Uninstall invented per module.** One module has a mage target and a
  Makefile target that do different things, one tears down the whole control
  plane with shell scripts, and two have no uninstall.
* **Inconsistent flags.** On core `tptctl` and every other generated command,
  `-i/--control-plane-name` selects the control plane to connect to. On the
  generated install command, `--control-plane-name` names the child to install
  on. Modules ended up with
  one meaning, the other, or both under different names.

The causes are in the SDK, not in the modules:

1. Behavior that every module needs lives in scaffolding, which the SDK never
   updates.
2. The installer has no extension points, so excluding and forking it is the
   only way to extend it.
3. The plugin contract is implicit and untested.
4. There is no generated uninstall.
5. Nothing tells a module that its generated code is out of date.
6. The SDK gives the control plane name flag two meanings.

## System Overview

```mermaid
flowchart TB
    person["Person running<br/>tptctl &lt;module&gt; install"]
    job["Install job<br/>(plugin image, run by the<br/>control plane controller)"]

    subgraph plugin["Plugin binary (module repo)"]
        cmd["Install command<br/>install_gen.go (boilerplate)"]
        inst["Installer<br/>installer_gen.go (boilerplate)"]
        hooks["Install hooks<br/>(module code)"]
    end

    lib["Install library<br/>pkg/threeport-installer/v0, pkg/cli/v0<br/>(threeport)"]
    cfg[("Install config<br/>file or stored Secret")]
    cp["Control plane cluster"]

    person --> cmd
    job --> cmd
    cfg --> cmd
    cmd -->|"child named:<br/>record a delegated install"| lib
    cmd --> inst
    inst -->|"calls at fixed points"| hooks
    inst --> lib
    inst --> cp
    hooks --> cp
```

A module's install is built in layers, and each layer has one owner:

| Layer | Where it lives | Kind | Owner |
|---|---|---|---|
| Install library | `pkg/threeport-installer/v0` and `pkg/cli/v0` in threeport | Library | Core Threeport |
| Installer | `pkg/installer/v0/installer_gen.go` | Boilerplate | SDK |
| Install, uninstall and root commands | `cmd/<module>/cmd/*_gen.go` | Boilerplate | SDK |
| Install hooks | The package named in the SDK config | Module code | Module |
| Install config | A YAML file, stored as a Secret | Data | Whoever installs the module |

The rule that holds these layers together: **everything that every module
needs is library code or boilerplate, and a module's own install code lives
only in its hooks.** A module never edits, excludes or replaces a generated
installer file. A fix in the SDK or the library reaches every module the next
time it regenerates.

## Install Command

The install command is boilerplate, `cmd/<module>/cmd/install_gen.go`
([ADR 0007](adrs/0007-generate-install-command-as-boilerplate.md)). It runs
these steps:

1. Load the module's install hooks and read the install config: first the
   file given with `--install-config`, then any module flags, which override
   it. Call the `Validate` hook. Nothing has changed yet, so an invalid input
   fails the install cleanly.
2. Connect to the control plane selected by `-i/--control-plane-name` and
   `--threeport-config`.
3. If `--child-control-plane-name` names a child, store the install config in
   the child's control plane namespace, record a delegated install on the
   child and stop. The parent's control plane controller runs the install job.
4. Otherwise, get a Kubernetes client for the control plane's cluster, run the
   installer and store the install config for later installs.

A module that needs no extra install steps has no install code at all. A
module that does adds hooks ([Install Hooks](#install-hooks)). There is no
scaffolding file for the install command.

### Standard Flags

Every module's install command has these flags, and no module removes or
renames them:

| Flag | Meaning |
|---|---|
| `-i, --control-plane-name` | The control plane in the Threeport config to connect to. Defaults to the current control plane. A persistent flag on the plugin root command. |
| `--threeport-config` | Path to the Threeport config. A persistent flag on the plugin root command. |
| `--child-control-plane-name` | A child of the connected control plane to install on. The install is delegated to the connected control plane's controller. |
| `-r, --control-plane-image-namespace` | Image namespace for the module's images. Defaults to `ImageNamespace` from the SDK config. |
| `-t, --control-plane-image-tag` | Image tag for the module's images. Defaults to the plugin's version. |
| `--module-namespace` | Kubernetes namespace for the module. Defaults to `threeport-<module>`. |
| `--install-config` | Path to the module's install config. |
| `--image-pull-secret-file` | Docker config JSON for pulling from a private registry. |
| `--debug` | Sets `imagePullPolicy: Always` on the module's pods. |

`-i/--control-plane-name` has the same meaning on every plugin command and in
core `tptctl`: it chooses which control plane in the Threeport config to
connect to. A command that acts on a different control plane through the
connected one names it with a flag of its own, as core `tptctl upgrade` does
with `--old-control-plane-name` and the install command does with
`--child-control-plane-name` ([ADR 0011](adrs/0011-one-meaning-for-control-plane-name-flag.md)).

A module can add its own flags through the `Flags` hook. Every module flag
sets a field of the module's install config, and none is required.

### Plugin Root Command

The plugin root command is also boilerplate, `cmd/<module>/cmd/root_gen.go`.
It holds what every plugin needs to run any command:

* The persistent flags `--threeport-config`, `--provider-config` and
  `-i/--control-plane-name`.
* The call to `kube.AuthenticateToGkeAsOperator()`, skipped when
  `THREEPORT_MODULE_INSTALL_JOB` is set, because the install job runs as the
  control plane controller and not as a person.
* The pre-run function that loads the Threeport config and builds the API
  client.

Modules add their own commands in scaffolding, as they do today.

## Installer

The installer is boilerplate, `pkg/installer/v0/installer_gen.go`, and calls
library functions in `pkg/threeport-installer/v0` for anything that doesn't
depend on the module's own objects. `InstallModule` runs these steps, with the
hook calls marked:

1. Find the control plane's namespace from its `ControlPlaneInstance`.
2. Refuse a module namespace that another control plane owns.
3. Create the module namespace, labeled with its owner.
4. **`PreInstall` hook.**
5. Admit the module API to the control plane database with a network policy.
6. Copy the database certificates, encryption key, API and controller configs
   and the broker CA into the module namespace.
7. Issue the module's client and server certificates.
8. Build the module API deployment (with the database migrator as an init
   container), its service, and a deployment for each controller. Call the
   **`Component` hook** on each before applying it.
9. Apply them, with replicas by tier, anti-affinity and disruption budgets.
10. Wait for the module API to answer through the core API.
11. **`PostInstall` hook.**

Every step is idempotent. The install runs again for retries, for delegated
installs that the control plane repeats, and when a person reruns it to change
the image, so each run converges on the same result.

## Install Hooks

A module adds to its install with hooks ([ADR 0008](adrs/0008-extend-module-installers-with-hooks.md)).
It names a constructor in its SDK config, in the same way as
`ControllerStartupHook`:

```yaml
Installer:
  Hooks:
    PackagePath: github.com/qleet/qleet-threeport-module/pkg/installer/v0/hooks
    FuncName: NewInstallHooks
```

The constructor returns an implementation of `ModuleInstallHooks`, defined in
`pkg/threeport-installer/v0`:

```go
// ModuleInstallHooks adds module-specific steps to a generated module install
// and uninstall.
type ModuleInstallHooks interface {
	// Config returns a pointer to the module's install config, which the
	// install command fills from --install-config and module flags.
	Config() any

	// Flags adds module flags to the install command. Each flag sets a field
	// of the install config.
	Flags(flags *pflag.FlagSet)

	// Validate checks the install config before anything is changed.
	Validate(ctx *ModuleInstallContext) error

	// PreInstall runs after the module namespace exists and before the
	// module's components are deployed.
	PreInstall(ctx *ModuleInstallContext) error

	// Component can change a component's manifest before it is applied.
	Component(ctx *ModuleInstallContext, name string, obj *unstructured.Unstructured) error

	// PostInstall runs after the module API answers.
	PostInstall(ctx *ModuleInstallContext) error

	// PreUninstall runs before anything is removed, and can refuse the
	// uninstall.
	PreUninstall(ctx *ModuleInstallContext) error

	// PostUninstall runs after the module's components are removed.
	PostUninstall(ctx *ModuleInstallContext) error
}
```

A module embeds `ModuleInstallHooksBase`, which implements every method as a
no-op, and overrides only the ones it needs. Adding a method to the interface
later doesn't break modules that embed the base. A module with no `Hooks` in
its SDK config gets the base.

`ModuleInstallContext` gives each hook what the installer has: the Kubernetes
client and REST mapper, the Threeport API client and endpoint, the loaded
Threeport config, the control plane's name, namespace and Kubernetes runtime
instance, the module namespace, whether auth is enabled, the module's image
namespace and tag, and the install config that `Config` returned.

Hooks follow the installer's rules:

* **Idempotent.** A hook runs on every install, so it adopts what an earlier
  run created.
* **Unattended.** A hook never prompts and never reads local files. Its inputs
  come from the install config ([ADR 0009](adrs/0009-module-installs-run-unattended.md)).
* **Additive.** The `Component` hook can add environment variables, volumes,
  annotations and other settings. It must not change names, labels or
  selectors, because control plane lifecycle code finds module deployments by
  them.
* **Undone on uninstall.** Anything a hook creates outside the module
  namespace, a `PreUninstall` or `PostUninstall` hook removes.

### Example: The Qleet Module

The Qleet module maintains a forked installer today. With hooks, its extra
steps map onto these hook points:

| Qleet install step | Hook |
|---|---|
| Check the Threeport image config and gateway certificate inputs | `Validate` |
| Set up external-dns on GCP and deploy it | `PreInstall` |
| Install the APISIX gateway and its config | `PreInstall` |
| Create the Postmark credentials, APISIX admin key and API server config in the module namespace | `PreInstall` |
| Add gateway and email settings to the module API deployment | `Component` |
| Seed the default control plane definitions | `PostInstall` |
| Remove the gateway, external-dns and GCP resources | `PreUninstall`, `PostUninstall` |

The gateway certificate and key, the GCP project and region, and the Postmark
token become fields of Qleet's install config.

## Install Config

A module that needs inputs beyond the standard flags defines an install config
struct and returns it from its `Config` hook
([ADR 0009](adrs/0009-module-installs-run-unattended.md)). The install
command fills it in this order, each source overriding the one before it:

1. Defaults set by the module.
2. The YAML file given with `--install-config`.
3. Module flags.

Install config values are inline, not paths to local files. A certificate, for
example, is a PEM string in the YAML, not a file path. The `Validate` hook
reports a missing required value.

Each install that has an install config stores it in a Secret named
`threeport-<module>-install-config`, under the key `config.yaml`, in the
control plane's namespace. A delegated install stores it in the child's
control plane namespace before recording the request. The install job mounts
the Secret and passes `--install-config`, so an install the control plane runs
later, such as a blue-green copy or a repair, uses the same inputs.

The result is that **every module can be installed with the standard flags and
an install config, without a person present.**

## Install Job and the Plugin Contract

The control plane controller runs the install job for delegated installs, for
blue-green copies of a child and to repair a module whose API deployment is
missing. Any plugin image that meets this contract can be run that way:

| Item | Contract |
|---|---|
| Image | `<image namespace>/threeport-<module>-plugin:<tag>`, built by the generated `build:pluginImage` target from the module's Dockerfile. |
| Binary | `/<module>`, with any `-` in the module name replaced by `_`. |
| Arguments | `install --control-plane-image-namespace <ns> --control-plane-image-tag <tag>`, plus `--module-namespace <ns>` when it is not the default and `--install-config <path>` when an install config is stored. |
| Environment | `THREEPORT_MODULE_INSTALL_JOB` is set. The plugin installs on the control plane it is connected to and never delegates. |
| Threeport config | Mounted at `/root/.threeport/config.yaml`, with the target control plane as the current control plane. |
| Install config | When stored, mounted from the `threeport-<module>-install-config` Secret. |
| Identity | The job runs as the `control-plane-controller` service account in the target control plane's namespace, not as a person. |
| Result | Exit code 0 when the module is installed and its API answers. The controller runs up to 3 attempts, each with a 900-second deadline. |

The generated `cmd/<module>/cmd/install_contract_gen_test.go` runs the install
command's argument parsing with the job's arguments and environment, so a
module that would break the contract fails its own tests.

## Uninstall

`tptctl <module> uninstall` is boilerplate, `cmd/<module>/cmd/uninstall_gen.go`,
and calls `UninstallModule` in the generated installer
([ADR 0010](adrs/0010-generate-module-uninstall.md)). It runs these steps:

1. Block new module objects. The uninstall sets `UninstallStarted` on the
   module's `ModuleApi` record and creates its progress record (see below).
   While `UninstallStarted` is set, the core API's `ModuleRouter` refuses
   requests that create objects on the module's routes. It still passes
   reads, updates and deletes, so the module's controller can finish deleting
   objects.
2. List the module's objects with the module's generated client and refuse
   while any exist, including objects still scheduled for deletion. Their
   deletion finishes only when the module's controller has cleaned up after
   them, so the controller has to keep running until then. The SDK knows the
   module's objects from its SDK config.
3. **`PreUninstall` hook.** A module can refuse here too, for example while
   core objects it created still exist, and can start removing what it
   created outside the module namespace.
4. Delete the module's disruption budgets and scale its API and controllers to
   zero, so the module API doesn't re-register while it is removed.
5. Run the module's database migrator with `down-to 0` as a job to drop the
   module's tables from the control plane database. `down-to 0` rolls back
   every migration, where `down` would roll back only the last one, and it
   does nothing when there is nothing left to roll back. `--keep-data` skips
   this step.
6. Delete the module namespace, the module's database network policy in the
   control plane namespace and the stored install config.
7. Delete the module's registration records: its `ModuleObject`,
   `ModuleController` and `ModuleApiRoute` records, then its `ModuleApi`.
8. **`PostUninstall` hook.**

When step 2 or step 3 refuses, the uninstall clears `UninstallStarted` and
deletes its progress record, so the module works normally until the uninstall
is run again.

Step 1 comes before the check in step 2 so that the check stays true. Once
step 2 finds no objects, none can be created until the module is gone,
because the block is stored on the `ModuleApi` record and holds even if the
uninstall is interrupted.

`UninstallStarted` also keeps the control plane from bringing the module
back while it is removed. Control plane lifecycle code acts on every module
that has a `ModuleApi` record. On each `ControlPlaneInstance` reconcile,
`ReconcileInstalledModuleImages` resumes stopped module deployments and turns
a missing API deployment into an install job. Reinstall, restore and
blue-green upgrades redeploy installed modules. All of these skip a module
whose `UninstallStarted` is set. A delegated install job for that module is
not started, and an install command refuses it until the uninstall finishes.
The field stays set until step 7 deletes the `ModuleApi` record, so the
control plane leaves the module alone through every later step, and after an
interrupted uninstall, until a rerun finishes it.

An uninstall records its progress, so that one interrupted after step 4 can
still finish. Steps 2 and 3 need the module API, which step 4 stops. In
step 1, the uninstall creates a ConfigMap named `threeport-<module>-uninstall`
in the control plane namespace. It records each later step there as that step
finishes, and deletes the ConfigMap after step 8. The control plane namespace
outlives the module namespace, the module's tables and its registration
records, so the record survives every step.

A rerun that finds the ConfigMap runs step 1 again, which does nothing if the
block is already set, and continues from the first step not recorded. A rerun
skips the check only after it has been recorded as passed, and the check only
passes while the block is set, so no objects can have been created since.
Every step is idempotent, so a step that was interrupted before it was
recorded runs again safely.

## Keeping Modules Current

A module is current when regenerating it with the SDK version that matches its
pinned `github.com/threeport/threeport` version changes nothing
([ADR 0012](adrs/0012-check-modules-for-sdk-drift.md)):

* `threeport-sdk gen --check` generates in memory and compares with the repo.
  It fails when a boilerplate file differs, when the SDK's version doesn't
  match the version the module pins, or when an excluded file still carries
  the boilerplate header. It reports, without failing, scaffolding that
  differs from what the SDK would scaffold today and the size of each excluded
  file's difference from the generated version.
* The generated `mage install:threeportSdk` target installs the SDK version
  that `go.mod` pins.
* The SDK generates a CI workflow that runs both, then builds and tests the
  module, on every pull request.

Modules pin tagged Threeport releases, not pseudo-versions, and regenerate
when they move to a new release.

## Migration

| Today | Target |
|---|---|
| Install command in scaffolding (`install.go`), frozen at the SDK version that wrote it | Install command in boilerplate (`install_gen.go`). No install command scaffolding. |
| Plugin root command, including the GKE operator call, in scaffolding (`root.go`) | Shared root command setup in boilerplate (`root_gen.go`). Module commands in scaffolding. |
| No installer extension points. Modules exclude `installer_gen.go` and fork it. | Install hooks named in the SDK config. Nothing in the installer is excluded. |
| Module inputs as flags, some required, some local file paths | Install config from a file or a stored Secret. No required module flags. |
| Install job arguments documented only in code | The plugin contract, documented here and tested in each module |
| No uninstall. Modules write their own or have none. | Generated `tptctl <module> uninstall` with uninstall hooks |
| `--control-plane-name` means the connected control plane everywhere except the install command, where it names the child | `-i/--control-plane-name` always means the connected control plane. `--child-control-plane-name` names a child. |
| Nothing detects generated code that is out of date | `threeport-sdk gen --check` in a generated CI workflow |

The SDK changes land in this order. Each module then moves over by
regenerating, deleting its old `install.go` and adding hooks if it needs them.

1. Boilerplate install command, plugin root command, and install hooks. These
   can land in parallel.
2. Install config, then storing it for the install job.
3. Uninstall, the control plane name flag, the plugin contract test and
   `gen --check`.
4. The generated CI workflow.

`threeport-sdk gen` reports a scaffolded `install.go` that defines
`installCmd`, which would conflict with the boilerplate install command, and
tells the module developer to move any module flags into hooks and delete it.

## Open Questions

* **Install config on blue-green copies.** A blue-green copy of a child moves
  the control plane to a new namespace. The stored install config has to move
  with it, alongside the module secrets the copy already handles.
* **Delegated uninstall.** This architecture uninstalls a module only from the
  control plane the plugin connects to. Uninstalling from a child through its
  parent would need a request and job like the delegated install.
* **Image flag names.** `--control-plane-image-namespace` and
  `--control-plane-image-tag` set the module's images, not the control plane's,
  and `tptctl upgrade module` calls the same setting `--module-image-namespace`.
  Renaming them means the install job must keep passing the old names to
  plugins that only know them.
* **Module NATS streams.** Whether uninstall deletes the module's JetStream
  stream, or leaves it for a reinstall.
* **A generic installer.** Most of `installer_gen.go` depends only on the
  module's name and controller list. It could become a library function that
  takes those as input, leaving the SDK to generate only the call.

## Code Map

| Concern | Location |
|---|---|
| Installer generator | `pkg/sdk/v0/gen/pkg/installer/installer.go` (threeport) |
| Install, root and other plugin command generators | `pkg/sdk/v0/gen/cmd/cli/` (threeport) |
| Build targets, including the plugin image | `pkg/sdk/v0/gen/root/magefile.go` (threeport) |
| SDK config schema, including `ExcludeFiles` and `ControllerStartupHook` | `pkg/sdk/v0/config.go` (threeport) |
| Boilerplate and scaffolding headers | `pkg/sdk/v0/markers.go` (threeport) |
| Installer library functions | `pkg/threeport-installer/v0/` (threeport) |
| Delegated installs (`InstallThroughController`, `InstallModule`) | `pkg/cli/v0/control_plane_ops.go` (threeport) |
| Install job and its arguments | `pkg/threeport-installer/v0/module_install.go` (threeport) |
| Plugin image name | `pkg/threeport-installer/v0/module_image.go` (threeport) |
| Install job runs and repairs | `internal/control-plane/v0_control_plane_instance.go`, `pkg/threeport-installer/v0/module_lifecycle.go` (threeport) |
| Module registration records and routing, where uninstall blocks new objects | `pkg/api/v0/module.go`, `pkg/api/v0/module_router.go` (threeport) |
| Control plane lifecycle code that skips modules being uninstalled | `pkg/threeport-installer/v0/module_lifecycle.go`, `modules.go`, `module_redeploy.go`, `module_install.go` (threeport) |
| Generated installer and install command | `pkg/installer/v0/installer_gen.go`, `cmd/<module>/cmd/install.go` (module) |
