# Control Planes

Control planes in Threeport offer a mechanism to provision new Threeport control
planes using an existing Threeport control plane.

We don't recommend managing multiple Threeport control planes unless you have a
compelling use case for it.  It adds complexity to your systems that you may not
need.

One possible use case is for a large organization with a central IT team that
wants to provide dedicated Threeport control planes to different lines of
business.

This diagram shows a "parent" control plane run by central IT that an Admin uses
to provision new "child" control planes for teams in other parts of the
organization to use.

![Multiple Threeport](../img/MultipleThreeportControlPlanes.drawio.svg)

In this model, central IT can provide Threeport as a service to internal teams,
each with dedicated, segregated Threeport control planes to orchestrate their
applications.

## Control Plane Definition

The definition for a new Threeport control plane allows you to disable auth
(only appropriate for test environments) and gives you the option to register
the parent control plane with the child so the hierarchy is known to each control
plane.

Reference:
[ControlPlaneDefinition](https://pkg.go.dev/github.com/threeport/threeport/pkg/api/v0#ControlPlaneDefinition)

## Control Plane Instance

The control plane instance allows you to nominate the Kubernetes namespace where
the Threeport control plane will be deployed.  Since a Threeport control plane
has a `ControlPlaneInstance` object stored in its database that represents
itself (as distinct from control plane instances that are created separately),
this information is also represented on this object.  This object also records
whether it is a "Genesis" control plane, i.e. was bootstrapped with tptctl
rather than deployed as a child of another Threeport control plane.

Reference:
[ControlPlaneInstance](https://pkg.go.dev/github.com/threeport/threeport/pkg/api/v0#ControlPlaneInstance)

## Upgrading a Child

Stay connected to the parent.  A command pointed at a child is refused.
`--control-plane-image-namespace` and `--module-image-namespace` are
optional.
Blue-green needs a storage bucket, and that exists only for GCP.
The new namespace is the new control plane name.

Patch the connected control plane.

```bash
tptctl upgrade control-plane image \
  --control-plane-image-tag [image tag]
```

Patch a child.  The parent controller applies the tag.

```bash
tptctl upgrade control-plane image \
  --old-control-plane-name [child name] \
  --control-plane-image-tag [image tag]
```

Install a new deployment of the connected control plane at this tptctl
version.

```bash
tptctl upgrade control-plane blue-green \
  --new-control-plane-name [new control plane name] \
  --control-plane-image-namespace [image namespace] \
  --control-plane-image-tag [image tag]
```

Ask the parent controller to install a new deployment of a child at the
controller version.

```bash
tptctl upgrade control-plane blue-green \
  --old-control-plane-name [child name] \
  --new-control-plane-name [new control plane name] \
  --control-plane-image-namespace [image namespace] \
  --control-plane-image-tag [image tag]
```

Either blue-green command runs preflight checks before it stops anything.  The
checks confirm the source exists, the new name is free, no upgrade is pending,
and the images exist in their registry.  Add `--dry-run` to run only the checks.

```bash
tptctl upgrade control-plane blue-green \
  --new-control-plane-name [new control plane name] \
  --dry-run
```

Patch a module image on the connected control plane.

```bash
tptctl upgrade module image \
  --module-name [module name] \
  --module-image-tag [module image tag]
```

Patch a module image on a child.

```bash
tptctl upgrade module image \
  --old-control-plane-name [child name] \
  --module-name [module name] \
  --module-image-tag [module image tag]
```

Ask the parent controller to redeploy a child with a new module in place of
an old one.  The new module has its own name, and it installs into its own
namespace: `--new-module-namespace`, or `threeport-` and the kebab of
`--new-module-name` when that flag is empty.  The new name must end in
`-module-api` and must not be an installed module's, and the namespace must not
be one an installed module runs in, which is the one its endpoint records,
including one set with `--module-namespace` at install.  The image namespace is the old module's
unless you pass `--module-image-namespace`.  The old module keeps its recorded
image and keeps running.

The child keeps the image namespace and tag it runs, unless you pass
`--control-plane-image-namespace` or `--control-plane-image-tag`.  Once the new
control plane answers, the controller runs the install job for the new module.
When the install succeeds, the controller deletes the old module's namespace and
then the old control plane.  Until then both stay, so a failed install leaves
them to fall back to.  If the install fails three times, the controller records a
`ModuleInstallFailed` event and keeps the old control plane.  Reinstall the module
on the child with the corrected image to finish, and the old module's namespace
and the old control plane are removed when that install succeeds: the old
control plane's namespace records the old module's and the new module's names.
An install of another module on the child leaves them in place.

The connected control plane cannot be replaced this way: a module blue-green
needs `--old-control-plane-name`, because the parent controller runs the
install job for the new module.

```bash
tptctl upgrade module blue-green \
  --old-control-plane-name [child name] \
  --new-control-plane-name [new control plane name] \
  --old-module-name [old module name] \
  --new-module-name [new module name] \
  --new-module-namespace [new module namespace] \
  --module-image-tag [module image tag]
```

Install the module on the connected control plane.

```bash
tptctl $module install \
  --control-plane-image-namespace [image namespace] \
  --control-plane-image-tag [image tag]
```

Ask the parent controller to install the module on a child.

```bash
tptctl $module install \
  --control-plane-name [child name] \
  --control-plane-image-namespace [image namespace] \
  --control-plane-image-tag [image tag]
```

Preview the infrastructure diff and apply it if you accept.
`--yes` skips the prompt.

```bash
tptctl upgrade infrastructure
```

## Next Steps

For more information about Threeport architecture to understand how Threeport
works and how it is bootstrapped, see our [Architecture Overview
document](../architecture/overview.md)

