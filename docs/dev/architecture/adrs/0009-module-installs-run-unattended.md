# ADR 0009: Module Installs Run Unattended

* Status: Accepted
* Date: 2026-12-15

## Context

A module is installed in two ways. A person can run `tptctl <module> install`
from a workstation. The control plane controller can also run the install
itself, as a Kubernetes Job from the module's plugin image. It does this for an
install on a child control plane, when a child is copied in a blue-green
upgrade and when a module's API deployment is missing. See
[Module Installers: Install Job and the Plugin Contract](../module-installers.md#install-job-and-the-plugin-contract).

The install job passes the plugin only the image namespace, the image tag and,
sometimes, the module namespace. A module whose install needs anything else
can't be installed by the job. The Qleet module's install requires paths to a
local certificate and key, and takes GCP and email settings as flags, so the
control plane can't install it on a child or reinstall it on a blue-green copy.

This ADR decides how a module's install gets the inputs it needs beyond the
standard flags.

## Considered Options

### Option 1: Flags Only

Module inputs stay as flags. The install job passes no module flags, so a
module that needs them can't be installed by the control plane.

Pros:

* No change.

Cons:

* Modules with inputs can't use delegated installs, blue-green copies or
  repair, and nothing tells their developers.

### Option 2: Pass Module Flags Through the Install Request

The delegated install records the module's flags on the install request, and
the job passes them back.

Pros:

* Modules keep their flags.

Cons:

* The install request is a field on `ControlPlaneInstance`, so secret values,
  such as an email service token or a private key, would be stored there.
* Flags that are paths to local files still can't work in the job.

### Option 3: An Install Config, Stored as a Secret

A module defines an install config struct. The install command fills it from a
YAML file given with `--install-config`, then from module flags. Values are
inline, not file paths. Each install stores the config in a Secret in the
control plane's namespace, and the install job mounts it.

Pros:

* Every module can be installed without a person present.
* Secret values stay in a Kubernetes Secret, next to the control plane's other
  secrets.
* Later installs, such as repairs and blue-green copies, reuse the same inputs.

Cons:

* Module developers have to move inputs into a config struct.
* People installing a module write a YAML file for inputs that were flags.
  Module flags can still set the same fields.

## Decision

We chose Option 3. Every module can be installed with the standard flags and
an install config. No module flag is required, and no module input is a path
to a local file.

The install config is stored in a Secret named
`threeport-<module>-install-config`, under the key `config.yaml`, in the
control plane's namespace. A delegated install stores it in the child's
control plane namespace before recording the request. The install job mounts
it and passes `--install-config`.
[Module Installers: Install Config](../module-installers.md#install-config)
describes the order in which sources override each other.

## Consequences

* The install job works for every module.
* The `Config`, `Flags` and `Validate` hooks
  ([ADR 0008](0008-extend-module-installers-with-hooks.md)) carry a module's
  inputs.
* The install job passes `--install-config` only when a config is stored, so
  plugins built before this change still run.
* Install config Secrets have to move with a control plane when it is copied
  in a blue-green upgrade. This is an open question in the architecture.
* Uninstall deletes the stored install config.
