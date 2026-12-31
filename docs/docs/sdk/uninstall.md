# Uninstall

The SDK generates an uninstall for every module, beside its install. It removes
everything the install added to a control plane:

```bash
tptctl widget uninstall
```

The command is generated in `cmd/<module>/cmd/uninstall_gen.go`. It calls
`Uninstall<Module>Module` in the generated `pkg/installer/v0/installer_gen.go`.

## Delete the Module's Objects First

The uninstall is refused while any object the module serves exists, in any
version. That includes an object that is scheduled for deletion and waiting for
its controller. The command lists what it found. Delete those objects, wait
until they are gone, and run it again.

The plugin and the installed module can be different versions. The uninstall also
looks for objects of the types the installed version registered and the plugin
doesn't have, because their tables are dropped too. A type only the plugin has is
passed over. So is one that an earlier version registered and the installed one no
longer serves, with a warning. That takes an answer from the module's own API
server. Until the control plane has loaded the module's routes, or while an upgrade
of the module is still replacing pods, the uninstall is refused, because objects
could exist that it can't see. Wait a minute and run it again.

While it checks, the Threeport API refuses requests that create objects of the
module, with a `409 Conflict`. It still serves reads, updates and deletes, so the
module's controllers can finish. If the uninstall is refused, creates work again.

A create that was already on its way when the uninstall started can't slip
through. The module's API server checks again in the transaction that stores the
object, so either the uninstall finds the object or the create is refused. This
is in the generated create handlers. A module that creates objects in a handler of
its own calls the same check in that handler's transaction, before it stores the
object:

```go
err := apiserver_lib.RefuseCreateDuringUninstall(tx, "widget.example.com/widget-module-api")
```

The running API server needs the check. If the installed version of the module
was generated before the SDK had it, update the module before you uninstall it.

## What It Removes

1. The module's deployments are scaled to zero.
2. The module's tables are dropped from the control plane database. A Job in the
   module's namespace runs the installed version of the module's database
   migrator, and rolls back every migration.
3. The module's Kubernetes namespace is deleted, with the network policy that let
   the module reach the database.
4. The module's registration is deleted: its objects, controllers, API routes and
   API.
5. The module's stored [install config](install-config.md) is deleted.

The three tables that record which of the module's migrations have run stay in
the database. If a failed migration is recorded there, a later install stops
until the record is cleared.

### Keep the Data

With `--keep-data`, the module's tables stay, and a later install of the module
uses them:

```bash
tptctl widget uninstall --keep-data
```

## If It Is Interrupted

Run the same command again. The uninstall records its progress in the ConfigMap
`threeport-<module>-uninstall` in the control plane's namespace, and continues
from there. Once the checks have passed it only goes forward, so a rerun doesn't
check for objects again.

Only one uninstall of a module runs at a time. A second command is refused while
the first is running. An uninstall that was killed looks as if it might still be
running, so the next one waits 20 seconds to make sure, then takes over.

Until it finishes, the control plane doesn't restart, repair or redeploy the
module, and an install of the module is refused.

A rerun has to make the same choice about `--keep-data` once the tables have been
dealt with. If the tables can't be dropped, the error names the Job to read the
logs of. Fix the cause and run the uninstall again, or run it with `--keep-data`
to leave the tables. That stops a Job that is still dropping them, but the tables
it already dropped are gone.

Uninstalling a module that isn't installed succeeds.

## When It Is Refused

Apart from objects that exist, the uninstall is refused, and changes nothing,
when:

* The module's namespace also holds another module, or is the control plane's
  own. Deleting it would remove those too.
* The module's namespace was installed by another control plane.
* An install of the module is running.
* The module's `PreUninstall` hook returns an error.

## Add Steps to the Uninstall

A module that creates anything outside its namespace, such as a cloud resource,
removes it in the `PreUninstall` or `PostUninstall`
[install hook](install-hooks.md#uninstall-hooks).

## Uninstall from a Child Control Plane

Connect to the child itself, with `--control-plane-name`. The uninstall can't be
run on a child through its parent, as an install can with
`--child-control-plane-name`.

## Modules That Keep Their Own

A module that lists `pkg/installer/v0/installer_gen.go` in `ExcludeFiles` has no
generated uninstall, so the SDK doesn't generate the command for it either.

A module that wrote its own uninstall command has to choose one. If a file in
`cmd/<module>/cmd` defines `uninstallCmd`, `threeport-sdk gen` prints a warning,
and the plugin doesn't compile until you do one of these:

* Move the module's own steps into hooks and delete the file.
* Add `cmd/<module>/cmd/uninstall_gen.go` to `ExcludeFiles` to keep the module's
  command.
