# ADR 0011: One Meaning for the Control Plane Name Flag

* Status: Accepted
* Date: 2026-12-15

## Context

Core `tptctl` and module plugins use `-i/--control-plane-name` to choose which
control plane in the Threeport config to connect to. It defaults to the
current control plane. Core commands that act on a different control plane
through the connected one name it with a separate flag. `tptctl upgrade
control-plane` and `tptctl upgrade module`, for example, use
`--old-control-plane-name` and `--new-control-plane-name`.

The generated module install command is the exception. It uses
`--control-plane-name`, without `-i`, for the child control plane to install
on, through the connected control plane.

Modules have resolved this in different ways. One added both
`-i/--control-plane-name` for the connection and `--install-control-plane-name`
for the child. One uses `-i/--control-plane-name` for the connection only. Two
scaffolded the install command before it had either. A user who passes
`--control-plane-name <child>` to an install expecting the usual meaning gets
a delegated install instead.

This ADR decides what the flag means on the install command.

## Considered Options

### Option 1: Keep the Install Command's Meaning

Pros:

* No flag change for modules that already have the current scaffolding.

Cons:

* The same flag means different things on the install command and on every
  other command, and modules keep diverging.

### Option 2: Follow the Core Convention

`-i/--control-plane-name` always chooses the connection. The install command
names the child with its own flag, `--child-control-plane-name`, in the same
way as core's `--old-control-plane-name` and `--new-control-plane-name`.

Pros:

* One meaning across core `tptctl` and every plugin.
* The child flag says what it is: a delegated install only goes from a parent
  to its child.

Cons:

* Modules that scaffolded the install command after child installs were added
  have to change their flag.

## Decision

We chose Option 2. `-i/--control-plane-name` is a persistent flag on the
plugin root command and chooses the connected control plane on every command.
The install command names a child with `--child-control-plane-name`. Any
future plugin command that acts on a child through its parent uses the same
flag.

## Consequences

* The generated install command replaces its `--control-plane-name` child flag
  with `--child-control-plane-name`.
* Modules delete flags they added for either meaning, such as
  `--install-control-plane-name`, when they regenerate.
* The install job never passes a control plane name flag, so it is not
  affected.
