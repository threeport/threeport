# ADR 0008: Extend Module Installers with Hooks

* Status: Accepted
* Date: 2026-12-15

## Context

The SDK generates each module's installer, `pkg/installer/v0/installer_gen.go`,
as boilerplate. It deploys the standard module components: the module API with
its database migrator, and the module's controllers.

Some modules need more. The Qleet module installs an APISIX gateway,
external-dns and GCP resources before its components, adds gateway and email
settings to its API deployment, and seeds default control plane definitions
after its API is up.

The installer has no extension points. The only way to change it is to list
`installer_gen.go` under `ExcludeFiles` in the SDK config and maintain a copy.
That is what the Qleet module does. An excluded file stops receiving SDK
changes, so every core fix to the installer, such as the database network
policy, the namespace owner check or replicas by tier, has to be ported to the
copy by hand. The Qleet copy has several of these and lacks others.

The SDK already lets modules extend generated code in other places: an
`ApiObjectGroup` can name a `ControllerStartupHook`, and an object can set
`AllowCustomMiddleware`.

This ADR decides how a module adds steps to its install.

## Considered Options

### Option 1: Exclude and Fork

Keep the current approach. A module that needs more excludes the installer
and maintains its own.

Pros:

* No SDK work.
* The module can change anything.

Cons:

* Forked installers stop receiving fixes, which the Qleet module shows.
* A forked installer can stop meeting the plugin contract without anyone
  noticing.

### Option 2: Scaffolded Hook Functions

The SDK scaffolds `pkg/installer/v0/hooks.go` with empty functions, and the
generated installer always calls them, in the same way as the reconcile
functions in `internal/<group>/`.

Pros:

* Easy to find: every module has the file.

Cons:

* Every module carries an empty hooks file, even when it needs none.
* A changed or added hook signature breaks every module's build when it
  regenerates, because scaffolding is never updated.

### Option 3: A Hooks Interface Named in the SDK Config

`pkg/threeport-installer/v0` defines a `ModuleInstallHooks` interface and a
`ModuleInstallHooksBase` that implements every method as a no-op. A module
that needs hooks embeds the base, overrides what it needs and names its
constructor in the SDK config, in the same way as `ControllerStartupHook`.

Pros:

* A module with no extra steps has no hook code.
* New hook methods can be added without breaking modules that embed the base.
* The same pattern as the SDK's existing extension points.

Cons:

* A module can only extend the install where the interface allows. Needs that
  don't fit wait for a new hook method.

## Decision

We chose Option 3. A module names its install hooks constructor in the SDK
config:

```yaml
Installer:
  Hooks:
    PackagePath: <module path>/pkg/installer/v0/hooks
    FuncName: NewInstallHooks
```

The interface has these methods: `Config`, `Flags`, `Validate`, `PreInstall`,
`Component`, `PostInstall`, `PreUninstall` and `PostUninstall`. Each receives a
`ModuleInstallContext` that holds the clients and settings the installer has.
[Module Installers: Install Hooks](../module-installers.md#install-hooks)
defines them and the rules hooks follow.

A module never excludes `installer_gen.go`. When a module needs an extension
the interface doesn't offer, the SDK adds a method.

## Consequences

* The Qleet module can return to the generated installer, with its gateway,
  DNS, GCP, email and seeding steps in hooks.
* Core fixes to the installer reach every module, including ones with hooks.
* The interface is public API between threeport and modules. Methods are added
  to it, with no-op implementations in the base. They are not changed or
  removed without a major version.
* `threeport-sdk gen --check` reports an excluded `installer_gen.go`
  ([ADR 0012](0012-check-modules-for-sdk-drift.md)).
