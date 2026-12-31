# ADR 0010: Generate a Module Uninstall

* Status: Accepted
* Date: 2026-12-15

## Context

The SDK generates an install for every module, but nothing removes one.
Neither the SDK nor `tptctl` has a module uninstall. `pkg/threeport-installer/v0`
has an `UninstallModule` function that deletes the module namespace and the
`ModuleApi` record, but nothing calls it.

Modules have filled the gap in different ways. One has a mage target that
refuses while module objects exist, scales the module down, drops a database
and deletes the namespace, plus a Makefile target that removes images from a
kind node and deletes the namespace. One tears down the whole control plane
with shell scripts. Two have no uninstall.

Removing a module correctly takes steps that are easy to get wrong by hand:

* The module API re-registers on every start, so it has to stop before its
  registration records are deleted.
* Module tables live in the core `threeport_api` database, in tables prefixed
  with the module's API namespace. The per-module database the installer
  creates is unused (threeport/threeport#825), so dropping it leaves the
  module's tables in place.
* The installer creates a database network policy in the control plane
  namespace, outside the module namespace.
* Registration records require their `ModuleApi`, so they are deleted first.

This ADR decides where module uninstall comes from.

## Considered Options

### Option 1: Each Module Writes Its Own

Keep the current state, and document the steps.

Pros:

* No SDK work.

Cons:

* Each module gets the steps wrong in its own way.
* Core changes to the install, such as new resources outside the module
  namespace, need a matching change in every module's uninstall.

### Option 2: A Core `tptctl` Command

`tptctl uninstall module <name>` removes any module using its registration
records.

Pros:

* One implementation, with no module code.

Cons:

* Core `tptctl` doesn't know a module's objects, so it can't check that none
  are left.
* It can't call a module's hooks to remove what the module created outside its
  namespace.

### Option 3: A Generated Uninstall with Hooks

The SDK generates `UninstallModule` in the installer and
`tptctl <module> uninstall` as boilerplate. It uses the module's generated
client to check for objects and calls the `PreUninstall` and `PostUninstall`
hooks ([ADR 0008](0008-extend-module-installers-with-hooks.md)).

Pros:

* Every module gets the same correct uninstall.
* It knows the module's objects and can run the module's hooks.
* Core fixes reach every module when it regenerates.

Cons:

* An uninstall is only as current as the module's last regeneration.

## Decision

We chose Option 3. Every module has a generated `tptctl <module> uninstall`.
[Module Installers: Uninstall](../module-installers.md#uninstall) lists its
steps. It drops the module's tables by running the module's database migrator
with `down-to 0`, which rolls back every migration, and `--keep-data` skips
that step.

## Consequences

* Modules delete their own uninstall targets and scripts, and move any
  module-specific steps into uninstall hooks.
* A module with hooks that create resources outside its namespace has to
  implement the uninstall hooks that remove them.
* The core `UninstallModule` function is either extended to cover these steps
  for the generated code to call, or removed.
* `ModuleApi` gains an `UninstallStarted` field, and the core API's
  `ModuleRouter` refuses requests that create objects on a module's routes
  while it is set. This keeps new module objects from appearing between the
  uninstall's check and the module being stopped, including when an uninstall
  is interrupted and run again.
* Control plane lifecycle code skips a module whose `UninstallStarted` is set,
  so it doesn't restart a module that is being removed. This covers image
  reconcile and repair, reinstall, restore, blue-green upgrades, delegated
  install jobs and the install command.
* Uninstalling from a child control plane through its parent is not covered.
  It is an open question in the architecture.
