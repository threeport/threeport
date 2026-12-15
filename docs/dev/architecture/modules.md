# Threeport Modules

A Threeport module adds API objects and controllers to a running Threeport
control plane. Each module is developed in its own repo, generated and
maintained with the Threeport SDK, and installed into a control plane that
already exists.

This document describes how modules work and how they are built. It is kept up
to date with the code. For why modules have their own API server instead of
extending the core Threeport API, see
[ADR 0001: Control Plane Modules](adrs/0001-control-plane-modules.md). For how
modules are installed and uninstalled, including the target architecture for
module installers, see [Threeport Module Installers](module-installers.md).

## Contents

* [Context](#context)
* [System Overview](#system-overview)
  * [Example: Creating a Module Object](#example-creating-a-module-object)
* [Module Registration and Routing](#module-registration-and-routing)
* [Namespacing](#namespacing)
* [Installation](#installation)
  * [Installing from a Workstation](#installing-from-a-workstation)
  * [Installing Through the Control Plane](#installing-through-the-control-plane)
  * [Extending an Install](#extending-an-install)
  * [Uninstalling](#uninstalling)
  * [Control Plane Lifecycle](#control-plane-lifecycle)
* [Developing a Module with the SDK](#developing-a-module-with-the-sdk)
  * [1. Write the SDK Config](#1-write-the-sdk-config)
  * [2. Create the API Objects](#2-create-the-api-objects)
  * [3. Generate the Code](#3-generate-the-code)
  * [4. Write the Reconcilers](#4-write-the-reconcilers)
  * [5. Build and Install](#5-build-and-install)
* [Code Map](#code-map)

## Context

Modules orchestrate the app lifecycle for a specific type of app with a common
deployment pattern, such as a Django or Nuxt app. They extend the core
Threeport control plane by abstracting core Threeport objects such as these:

* `KubernetesWorkloadDefinition` (KWD) and `KubernetesWorkloadInstance` (KWI)
* `HelmWorkloadDefinition` and `HelmWorkloadInstance`

A module user works with simplified objects for their kind of app, such as
`DjangoDefinition` and `DjangoInstance`. The module's controller turns those
objects into the core Threeport objects that deploy the app: KWDs and KWIs, or
whichever primitives the module developer chooses. Core Threeport then takes
over from there.

Two modules built this way serve as reference implementations:

* `django-threeport-module`: `DjangoDefinition` and `DjangoInstance`
* `nuxt-threeport-module`: `NuxtDefinition` and `NuxtInstance`

Both render Kubernetes manifests for the app and its supporting services and
hand them to core Threeport as a KWD and KWIs.

## System Overview

```mermaid
flowchart LR
    user["tptctl + module plugin<br/>or any API client"]

    subgraph cp["Threeport control plane (Kubernetes)"]
        subgraph core["Core Threeport (threeport-control-plane namespace)"]
            coreApi["Threeport API<br/>with ModuleRouter"]
            coreCtl["Core controllers<br/>e.g. kubernetes-workload-controller"]
        end
        subgraph mod["Module (e.g. threeport-django namespace)"]
            modApi["Module API"]
            modCtl["Module controller"]
        end
        nats[("NATS JetStream")]
        db[("Database: threeport_api<br/>core and module tables")]
    end

    runtime["Kubernetes runtime<br/>running the app"]

    user -->|"all requests"| coreApi
    coreApi -->|"proxies module routes"| modApi
    coreApi --- db
    modApi --- db
    coreApi -->|"core object notifications"| nats
    modApi -->|"module object notifications"| nats
    nats --> coreCtl
    nats --> modCtl
    modCtl -->|"module objects and core objects<br/>(e.g. KWD, KWI)"| coreApi
    coreCtl -->|"deploys workloads"| runtime
```

The Threeport API is the only endpoint clients call. When a request path
matches a route that a module registered, the core API's `ModuleRouter`
reverse-proxies it to that module's API server. Every other request is served
by the core API as usual.

A module adds three components to the control plane, all deployed in the
module's own Kubernetes namespace:

| Component | What it does |
|---|---|
| Module API | Serves the REST API for the module's objects. It stores them in the core Threeport database, in tables prefixed with the module's API namespace, and publishes a notification to NATS on each create, update and delete. On startup it registers itself with the core API. |
| Database migrator | Runs as an init container on the Module API pod and migrates the module's tables in the core Threeport database. |
| Module controller | Subscribes to the module's NATS subjects and reconciles the module's objects. It calls the core API for everything, both its own module objects (which the core API proxies) and the core objects it creates. |

The module is also shipped as a `tptctl` plugin. The plugin installs the
module and provides the CLI commands for its objects.

### Example: Creating a Module Object

This is what happens when a user creates a `DjangoInstance`:

```mermaid
sequenceDiagram
    participant U as tptctl django
    participant C as Threeport API
    participant M as Django module API
    participant N as NATS
    participant D as Django controller
    participant K as Core workload controller

    U->>C: POST /threeport-io/v0/django-instances
    C->>M: proxy request
    M->>M: persist DjangoInstance
    M->>N: publish threeport-io_djangoInstance.create
    M-->>U: 201 Created (through the core API)
    N->>D: deliver notification
    D->>C: create KubernetesWorkloadInstance
    C->>N: publish core notification
    D->>C: update DjangoInstance with the KWI ID (proxied to the module API)
    N->>K: deliver notification
    K->>K: deploy the workload to the Kubernetes runtime
```

## Module Registration and Routing

A module tells the core API about itself by creating these objects in the core
API (defined in `pkg/api/v0/module.go`):

| Object | Represents |
|---|---|
| `ModuleApi` | The module's API server: its name, `ApiNamespace`, the `Endpoint` to proxy to, and the image namespace and tag the module was installed with. `(Name, ApiNamespace)` is unique. |
| `ModuleApiRoute` | One URL path the module API serves. `Path` is unique across all modules. |
| `ModuleObject` | One versioned API object the module manages, and the controller that reconciles it. |
| `ModuleController` | One controller and the name of its Kubernetes deployment. |

The module API calls `RegisterModule` (generated into
`pkg/api-server/v0/module_gen.go` in the module repo) on every startup. It
creates missing records and reuses existing ones. For an existing `ModuleApi`,
it refreshes supplied image namespace and tag values, but keeps the registered
`Endpoint`. Changing the module API's service address requires a separate update
to that record.

The core API keeps its `ModuleRouter` (`pkg/api/v0/module_router.go`) in line
with the `ModuleApiRoute` records:

* At startup it loads every route from the database.
* After a transaction that creates or deletes a route commits, the replica
  that handled the request reconciles that path against the database. It
  reads committed state, so a create or delete that rolls back never changes
  the router. If the read fails, the replica retries the path every 10
  seconds until it succeeds.
* Every 30 seconds each replica re-reads all routes. This is how the other
  replicas of the core API pick up a route change.

A route change therefore takes effect on the replica that handled it right
after the transaction commits, unless that replica's read fails, and on the
other replicas at their next re-read.
Until then, another replica can go on serving a deleted route, or not yet
serve a new one.

A request matches a route when the registered path is a prefix of the request
path, compared segment by segment. One registered route,
`/threeport-io/v0/django-instances`, therefore also covers
`/threeport-io/v0/django-instances/:id`.

When auth is enabled, the core API proxies to the module API over mTLS. The
module's installer signs the module API's server certificate with the
control plane's CA.

## Namespacing

A module's `ApiNamespace` (set in its SDK config, ideally a domain the module
author owns) keeps its names from colliding with core Threeport and with other
modules:

| Item | Django module example |
|---|---|
| API path prefix | `/threeport-io/v0/django-definitions` |
| NATS stream | `threeport-io_djangoStream` |
| NATS subjects | `threeport-io_djangoDefinition.create`, `.update`, `.delete` |
| `ModuleApi` name | `threeport.io/django-module-api` |
| Database tables | `threeport_io_v0_django_definitions`, `threeport_io_v0_django_instances` |

The module name (from `ModuleName` in the SDK config) sets the Kubernetes
namespace (`threeport-django`) and the plugin name (`tptctl django`).

## Installation

Every module is installed the same way: by its plugin's install command,
which runs the installer that the SDK generates for it. A person can run the
install from a workstation, and the control plane can run it from the
module's plugin image. Modules extend the install through hooks, never by
editing or excluding generated files.

[Threeport Module Installers](module-installers.md) describes this in full,
including the parts that aren't built yet. Its
[Migration](module-installers.md#migration) section lists them. The
decisions are recorded in ADRs
[0007](adrs/0007-generate-install-command-as-boilerplate.md) to
[0012](adrs/0012-check-modules-for-sdk-drift.md).

### Installing from a Workstation

A user installs a module in two steps:

1. Install the plugin binary in `~/.threeport/plugins/` (or in
   `$THREEPORT_PLUGIN_DIR`). `mage install:plugin` does this for a local
   build. `tptctl` runs any binary in that directory as a subcommand of the
   same name, unless the name clashes with a core command.
2. Run `tptctl <module> install`. The module's generated installer
   (`pkg/installer/v0/installer_gen.go`) does the following:
   * Creates the module namespace, labeled with the control plane that owns
     it, and refuses a namespace that another control plane owns.
   * Admits the module API to the control plane database with a network
     policy.
   * Copies the database certs, encryption key, API and controller configs
     and the broker CA from the core Threeport namespace into the module
     namespace. The copied API config is what points the module API at the
     core Threeport database.
   * Issues the module's client and server certificates.
   * Deploys the Module API, with the database migrator as an init
     container, and the module controller, with replicas by tier,
     anti-affinity and disruption budgets.
   * Waits until the module's routes answer through the core API.

The standard install flags, such as the image namespace and tag and the module
namespace, are listed in
[Module Installers: Standard Flags](module-installers.md#standard-flags).
Module-specific inputs come from an install config file
([ADR 0009](adrs/0009-module-installs-run-unattended.md)), so an install
never needs a person present. Install configs are not built yet. Until they
are, modules take their inputs as flags.

### Installing Through the Control Plane

The control plane controller also runs module installs itself, as a
Kubernetes Job from the module's plugin image,
`<image namespace>/threeport-<module>-plugin:<tag>`:

* For a delegated install, when `tptctl <module> install` is run against a
  parent and names one of its children.
* When a child is copied in a blue-green upgrade.
* When the controller finds a module whose API deployment is missing.

The job runs the same install command, so a module's plugin image must meet
the [plugin contract](module-installers.md#install-job-and-the-plugin-contract).
The generated `build:pluginImage` mage target builds the image.

### Extending an Install

A module that needs more than the standard components, such as a gateway or
seeded objects, adds install hooks: a type that implements
`ModuleInstallHooks`, named in the module's SDK config. The generated
installer calls the hooks at fixed points before, during and after the
install and uninstall. See
[Module Installers: Install Hooks](module-installers.md#install-hooks) and
[ADR 0008](adrs/0008-extend-module-installers-with-hooks.md).

A module never lists `installer_gen.go` under `ExcludeFiles`. An excluded
installer stops receiving fixes from the SDK.

Install hooks are not built yet. Until they are, a module that needs extra
install steps has to fork its installer, as the Qleet module does, and moves
to hooks when they land.

### Uninstalling

The generated uninstall is not built yet, so today modules have no standard
way to be removed.

`tptctl <module> uninstall`, generated for every module, blocks new module
objects and then refuses while any of the module's objects exist. Otherwise it
stops the module, drops its tables
from the control plane database, deletes its namespace and database network
policy, and deletes its registration records. See
[Module Installers: Uninstall](module-installers.md#uninstall) and
[ADR 0010](adrs/0010-generate-module-uninstall.md).

### Control Plane Lifecycle

Core Threeport uses the registration records to find and manage installed
modules when the control plane itself changes. The code is in
`pkg/threeport-installer/v0/` (`modules.go`, `module_redeploy.go` and
`module_lifecycle.go`):

* **Reinstall** (`tptctl reinstall`): before the control plane database is
  dropped, module controllers are scaled to zero, and their replica counts are
  restored afterward.
* **Restore and blue-green upgrade:** module controllers and API servers are
  stopped on the source control plane. Installed modules are then redeployed
  against the new control plane, with their endpoints, credentials and trust
  bundles updated to match it.
* **Image updates:** the control plane controller applies each module's
  recorded image namespace and tag to its deployments.

## Developing a Module with the SDK

A module is a Go project that imports `github.com/threeport/threeport` as a
library. The SDK treats any Go module other than threeport/threeport as a
module repo, and in a module repo it requires `ApiNamespace` to be set.

### 1. Write the SDK Config

`sdk-config.yaml` at the repo root is the source of truth for code generation.
Its schema is `SdkConfig` in `pkg/sdk/v0/config.go`. This is the Django
module's config:

```yaml
ModuleName: Django
ApiNamespace: threeport.io
ImageNamespace: ghcr.io/threeport
ApiObjectGroups:
- Name: django
  Objects:
    - Name: DjangoDefinition
      Versions: [v0]
      Reconcilable: true
      Tptctl:
        Enabled: true
    - Name: DjangoInstance
      Versions: [v0]
      Reconcilable: true
      Tptctl:
        Enabled: true
```

Each `ApiObjectGroup` gets one controller, which reconciles every object in the
group that has `Reconcilable: true`. Objects named `<X>Definition` and
`<X>Instance` in the same group are treated as a defined-instance pair, and the
SDK links them to each other.

### 2. Create the API Objects

`threeport-sdk create` generates scaffolding for each object in `pkg/api/v0/`,
for example `pkg/api/v0/django.go`. The developer then adds the fields that
module users will set. These structs are the module's data model.

A module object refers to core objects through foreign key fields. For
example, `DjangoDefinition.KubernetesWorkloadDefinitionID` is tagged
`relationship:"owns"`, and that tag stops the KWD from being deleted while the
definition still refers to it.

### 3. Generate the Code

`threeport-sdk gen` generates everything else from the SDK config and the API
object structs. Generated files are one of two kinds:

* **Boilerplate** (`*_gen.go`, headed `boilerplate generated by 'threeport-sdk gen'`)
  is regenerated on every run. Never edit it: change the SDK in
  threeport/threeport instead.
* **Scaffolding** (headed `scaffolding generated by 'threeport-sdk gen'`) is
  written once and never overwritten. This is where the module's own logic
  goes.

Code that every module needs, and that the SDK may need to fix later, belongs
in boilerplate or in threeport library code, not in scaffolding. Scaffolding
holds only module logic. A module extends boilerplate through the SDK's
extension points, such as `ControllerStartupHook`, custom middleware and
install hooks, and does not exclude it with `ExcludeFiles`. See
[ADR 0007](adrs/0007-generate-install-command-as-boilerplate.md) and
[ADR 0008](adrs/0008-extend-module-installers-with-hooks.md).

| Path in the module repo | Contents | Kind |
|---|---|---|
| `cmd/rest-api/` | Module API server, including module registration and NATS stream setup | Boilerplate |
| `cmd/database-migrator/` | Schema migrator; migrations live in `migrations/` | Boilerplate, plus migrations |
| `cmd/<group>-controller/` | Controller entry point that wires each reconciler to its NATS subject | Boilerplate |
| `cmd/<module>/` | `tptctl` plugin: `install`, `uninstall`, `create`, `get`, `delete` and so on | Mixed: the install, uninstall and root command setup are boilerplate, module commands are scaffolding. Today the install and root commands are still scaffolding. See [Module Installers: Migration](module-installers.md#migration). |
| `pkg/api-server/v0/` | Handlers, routes, versions, `RegisterModule` | Boilerplate, plus `routes/routes.go` for custom routes |
| `pkg/client/v0/` | Go client for the module's objects | Boilerplate |
| `pkg/config/v0/` | Config-file abstractions used by the plugin | Scaffolding |
| `pkg/installer/v0/` | Installer used by `tptctl <module> install` and `uninstall` | Boilerplate, extended with install hooks |
| `internal/<group>/` | Reconciler loops (`*_reconciler_gen.go`) and the reconcile functions (`v0_<object>.go`) | Boilerplate, plus scaffolding |
| `magefiles/` | Build, image, plugin install and dev targets | Boilerplate |

The generators themselves live in threeport/threeport under `pkg/sdk/v0/gen/`.
That package is organized to mirror the repo layout above. See
[Threeport SDK](../threeport-sdk.md) for how to work on them.

### 4. Write the Reconcilers

For each reconcilable object, the scaffolding in
`internal/<group>/v0_<object>.go` has three functions: `Created`, `Updated` and
`Deleted`. The generated reconciler loop decodes the NATS notification, locks
the object, calls the matching function and handles requeues. Each function
returns `(int64, error)`. A non-zero integer requeues the object after that
many seconds, and an error requeues it with backoff.

The reference modules follow this pattern:

* **Definition created:** render the app's Kubernetes manifests from the
  definition's fields. Create a KWD with them, then write the KWD's ID back
  onto the module definition.
* **Instance created:** if the definition's KWD doesn't exist yet, requeue.
  Otherwise, create a KWI for it on the requested Kubernetes runtime, falling
  back to the default runtime when none is set. Then write the KWI's ID back
  onto the instance.
* **Deleted:** delete the core object that the module created. Treat
  "not found" as success.
* **Idempotency:** a requeued reconcile runs again from the start. Before
  creating a core object, look it up by name and adopt it if it exists.

The controller uses the core Go client (`github.com/threeport/threeport/pkg/client/v0`)
for core objects and the module's generated client for its own objects. Both
point at the core API endpoint.

### 5. Build and Install

The generated magefile provides the build and dev workflow. For example:

* `mage build:allImagesDev` builds the API, database migrator, controller and
  plugin images and pushes them to a local registry.
* `mage install:plugin` installs the `tptctl` plugin.
* `tptctl <module> install` deploys the module into the control plane that
  the current Threeport config points to.
* `mage install:threeportSdk` installs the SDK version that matches the
  module's pinned Threeport version, and `threeport-sdk gen --check` fails
  when the module's generated code is out of date. The CI workflow that the
  SDK generates runs both on every pull request
  ([ADR 0012](adrs/0012-check-modules-for-sdk-drift.md)). None of these are
  built yet.

The README in each reference module walks through this end to end.

## Code Map

| Concern | Location |
|---|---|
| Module registry objects | `pkg/api/v0/module.go` (threeport) |
| Reverse proxy to module APIs | `pkg/api/v0/module_router.go` (threeport) |
| `tptctl` plugin discovery | `cmd/tptctl/cmd/root.go` (threeport) |
| Module handling in reinstall, restore and upgrade | `pkg/threeport-installer/v0/modules.go`, `module_redeploy.go`, `module_lifecycle.go` (threeport) |
| Module installer and install command generators | `pkg/sdk/v0/gen/pkg/installer/`, `pkg/sdk/v0/gen/cmd/cli/` (threeport) |
| Install job and delegated installs | `pkg/threeport-installer/v0/module_install.go`, `pkg/cli/v0/control_plane_ops.go` (threeport) |
| SDK config schema and validation | `pkg/sdk/v0/config.go` (threeport) |
| `threeport-sdk create` | `cmd/sdk/cmd/create.go`, `pkg/sdk/v0/create/` (threeport) |
| `threeport-sdk gen` | `cmd/sdk/cmd/gen.go`, `pkg/sdk/v0/gen/` (threeport) |
| Generated module registration | `pkg/sdk/v0/gen/pkg/api-server/module.go` (threeport), producing `pkg/api-server/v0/module_gen.go` (module) |
| Reconciler framework | `pkg/controller/v0/` (threeport) |
| Reference module logic | `internal/django/` (django-threeport-module), `internal/nuxt/` (nuxt-threeport-module) |
