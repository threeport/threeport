# Install Hooks

The SDK generates each module's installer, `pkg/installer/v0/installer_gen.go`.
It deploys the module API with its database migrator, and the module's
controllers. Install hooks let a module add its own steps to that install
without editing or excluding the generated installer, so fixes to the installer
reach your module the next time you run `threeport-sdk gen`.

> Don't list `installer_gen.go` under `ExcludeFiles` to add install steps. A
> copy of the installer stops receiving fixes. If the hooks below can't do what
> your module needs, ask for a new hook method.

## Configure Hooks

Write a package that returns your hooks, and name its constructor in the SDK
config:

```yaml
Installer:
  Hooks:
    PackagePath: github.com/example/widget-module/pkg/installer/v0/hooks
    FuncName: NewInstallHooks
```

`FuncName` must be an exported function with this signature:

```go
func NewInstallHooks() installer.ModuleInstallHooks
```

where `installer` is `github.com/threeport/threeport/pkg/threeport-installer/v0`.
The hooks package must not import your module's `pkg/installer/v0`, because the
generated installer imports the hooks package.

A module with no `Installer.Hooks` gets hooks that do nothing, and its install
is the standard one.

## Write Hooks

Embed `ModuleInstallHooksBase`, which implements every hook as a no-op, and
override the ones you need. New hook methods are added to the interface with
no-op implementations in the base, so your module keeps compiling.

```go
package hooks

import (
	"k8s.io/apimachinery/pkg/apis/meta/v1/unstructured"

	installer "github.com/threeport/threeport/pkg/threeport-installer/v0"
)

type widgetHooks struct {
	installer.ModuleInstallHooksBase
}

func NewInstallHooks() installer.ModuleInstallHooks {
	return &widgetHooks{}
}

// Component adds an environment variable to the module API deployment.
func (h *widgetHooks) Component(
	ctx *installer.ModuleInstallContext,
	name string,
	obj *unstructured.Unstructured,
) error {
	if obj.GetKind() != "Deployment" || name != "threeport-widget-api-server" {
		return nil
	}

	containers, _, err := unstructured.NestedSlice(
		obj.Object, "spec", "template", "spec", "containers",
	)
	if err != nil {
		return err
	}
	container := containers[0].(map[string]interface{})
	env, _ := container["env"].([]interface{})
	container["env"] = append(env, map[string]interface{}{
		"name":  "WIDGET_REGION",
		"value": "us-east-1",
	})

	return unstructured.SetNestedSlice(
		obj.Object, containers, "spec", "template", "spec", "containers",
	)
}
```

## Hook Points

The installer calls these hooks. A hook that returns an error stops the
install.

| Hook | When it runs |
|---|---|
| `Config` | When the install command starts, to get the module's [install config](install-config.md). |
| `Flags` | When the install command is set up, to add the module's flags. |
| `Validate` | Before the installer changes anything in the cluster. A returned error stops the install. |
| `PreInstall` | After the module namespace exists, before the module's components are deployed. |
| `Component` | On each component manifest, before the installer applies it. |
| `PostInstall` | After the module API answers through the Threeport API. |

`Component` is called for the module API deployment, the module API service and
each controller deployment. Its `name` is the name of the Kubernetes object:

| Component | Name |
|---|---|
| Module API deployment and service | `threeport-<module>-api-server` |
| A controller deployment | `threeport-<module>-<controller>-controller` |

The API deployment and the API service share a name, so use `obj.GetKind()` to
tell them apart.

`<module>` is the module name in kebab case. For a module named `Widget` with
a controller named `widget`, they are `threeport-widget-api-server` and
`threeport-widget-widget-controller`.

`Config`, `Flags` and `Validate` give the module an [install config](install-config.md).

### Uninstall Hooks

The module's [uninstall](uninstall.md) calls these:

| Hook | When it runs |
|---|---|
| `PreUninstall` | After the check that none of the module's objects exist, before anything is removed. The module is still running. A returned error refuses the uninstall, and the module keeps working. |
| `PostUninstall` | After the module's namespace and registration are removed. A returned error leaves the uninstall unfinished. |

An uninstall that is run again after an interruption, a refusal or an error can
call a hook again. `PostUninstall` can't use the module's API, its tables or
anything in its namespace.

### What a Hook Gets

Each hook receives a `ModuleInstallContext`:

| Field | Meaning |
|---|---|
| `KubeClient`, `KubeRestMapper` | Kubernetes client and REST mapper for the control plane's cluster. |
| `ApiClient`, `ApiEndpoint` | HTTP client and endpoint for the Threeport API. |
| `ThreeportConfig` | The loaded Threeport config, a `*cli.ThreeportConfig` from `github.com/threeport/threeport/pkg/cli/v0`. |
| `ControlPlaneName` | The control plane in the Threeport config that the install is connected to. |
| `ControlPlaneNamespace` | The Kubernetes namespace of the control plane the module installs into. |
| `KubernetesRuntimeInstance` | The Kubernetes runtime instance that hosts the control plane. |
| `ModuleNamespace` | The Kubernetes namespace of the module. |
| `AuthEnabled` | Whether auth is enabled on the Threeport API. |
| `ImageNamespace`, `ImageTag` | Where the module's images come from. |
| `InstallConfig` | The module's [install config](install-config.md), the struct `Config` returned, filled in. Nil when the module has none. |

In an uninstall, `ModuleNamespace`, `ImageNamespace` and `ImageTag` are those the
module was installed with, and `InstallConfig` is the config its last install
stored.

## Rules for Hooks

* **Idempotent.** A hook runs on every install, including retries and installs
  the control plane runs again, so it adopts what an earlier run created. An
  uninstall hook accepts that what it removes may be gone already.
* **Unattended.** A hook never prompts and never reads local files, because the
  control plane can run an install without a person present.
* **Additive.** `Component` can add environment variables, volumes, annotations
  and other settings. It must not change names, labels or selectors, because
  control plane lifecycle code finds module deployments by them.
* **Undone on uninstall.** Anything a hook creates outside the module namespace
  is removed by the `PreUninstall` or `PostUninstall` hook.
