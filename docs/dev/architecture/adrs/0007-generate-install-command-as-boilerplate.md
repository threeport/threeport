# ADR 0007: Generate the Module Install Command as Boilerplate

* Status: Accepted
* Date: 2026-12-15

## Context

The Threeport SDK generates two kinds of files in a module repo. Boilerplate
is regenerated on every run of `threeport-sdk gen`. Scaffolding is written once
and never overwritten, so the module developer can add to it.

A module's install command, `cmd/<module>/cmd/install.go`, is scaffolding. So
is the plugin's root command, `cmd/<module>/cmd/root.go`. Both hold behavior
that every module needs and that core Threeport changes over time:

* The install command hands an install for a child control plane to the
  control plane (`InstallThroughController`), and defines the flags that the
  control plane's install job passes.
* The root command sets up the Threeport config and API client, and must call
  `kube.AuthenticateToGkeAsOperator()` everywhere except in the install job.

Because these files are scaffolding, changes to their templates never reach
modules that already have them. Each module's copy is frozen at the SDK
version that wrote it. Four modules show the result: two lack child control
plane installs and the `--module-namespace` flag, one fixed a pre-run bug by
hand, and all four added the GKE call by hand, two of them incorrectly. See
[Module Installers: How Modules Drifted](../module-installers.md#how-modules-drifted).

This ADR decides where the SDK puts code that every module's plugin needs.

## Considered Options

### Option 1: Keep Scaffolding and Document Changes

Keep the install and root commands as scaffolding. Release notes tell module
developers what to change by hand when a template changes.

Pros:

* Module developers can change anything in these files.
* No migration for existing modules.

Cons:

* Every fix has to be applied by hand in every module, and some won't be.
  This is how the modules drifted.
* Nothing checks that a module applied a change.

### Option 2: Move the Commands into the Library

`pkg/cli/v0` exports a function that builds the install command from the
module's metadata, and the module's scaffolding calls it.

Pros:

* Fixes reach a module when it updates its Threeport dependency, without
  regenerating.

Cons:

* The command needs module-specific types, such as the module's generated
  installer and client, so the library function needs generics or callbacks
  for each of them.
* A module could still drop or wrap the call in its scaffolding.

### Option 3: Generate the Commands as Boilerplate

The SDK generates `install_gen.go` and `root_gen.go` as boilerplate. They call
library functions for anything that doesn't depend on the module. Modules
extend the install through hooks
([ADR 0008](0008-extend-module-installers-with-hooks.md)) and add their own
commands in scaffolding.

Pros:

* A fix reaches every module the next time it regenerates.
* The generated code can use the module's own types directly.
* The same approach the SDK already takes for the installer, API server and
  controllers.

Cons:

* Module developers can't change the standard install command, only extend it.
* Existing modules have to delete their scaffolded `install.go`, and move any
  setup they added to `root.go` into hooks or their own commands.

## Decision

We chose Option 3. Code that every module's plugin needs, and that the SDK may
need to fix later, is boilerplate or library code. Scaffolding holds only
module logic.

For the plugin, that means:

* `cmd/<module>/cmd/install_gen.go` holds the install command, its standard
  flags and the delegated install.
* `cmd/<module>/cmd/root_gen.go` holds the root command's persistent flags,
  the GKE operator call and the pre-run function.
* There is no install command scaffolding. Module install code goes in hooks.

## Consequences

* Fixes to the install and root commands reach a module when it regenerates.
* `threeport-sdk gen` detects a scaffolded `install.go` that defines
  `installCmd` and tells the developer to delete it after moving any module
  flags into hooks.
* The SDK must keep the install command's standard flags stable, because the
  install job passes them to plugins built from older SDK versions.
* A module that needs a different install command can no longer edit it, and
  needs a hook instead. When no hook fits, the SDK gains one.
