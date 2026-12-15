# Threeport Support Services

A support service is a workload that runs to serve a primary workload: a
gateway that routes requests to it, a DNS record that names it, a TLS
certificate, a secret or a database that it uses. Threeport delivers support
services through modules. Each support service implementation is a Threeport
module, developed in its own repo, that deploys the service using core
Threeport workload objects.

This document describes the target architecture for support services. Support
services are still defined in core Threeport and deployed with the Support
Services Operator (SSO) today. [Current State](#current-state) describes that
implementation and [Migration](#migration) describes what changes. For the
module system that support service modules are built on, see
[Threeport Modules](modules.md).

These ADRs record the decisions behind this architecture:

* [ADR 0002: Remove Support Services from Core Threeport](adrs/0002-remove-support-services-from-core.md)
* [ADR 0003: Retire the Support Services Operator](adrs/0003-retire-support-services-operator.md)
* [ADR 0004: Support Service Modules Deploy with Threeport Workload Objects](adrs/0004-support-service-modules-use-workload-objects.md)
* [ADR 0005: Deploy Capabilities on Demand](adrs/0005-deploy-capabilities-on-demand.md)
* [ADR 0006: Always Offer Config Passthrough for Instances](adrs/0006-config-passthrough-for-instances.md)

## Contents

* [Context](#context)
* [Terms](#terms)
* [Current State](#current-state)
* [System Overview](#system-overview)
* [Capabilities and Instances](#capabilities-and-instances)
* [Feedback Mechanism](#feedback-mechanism)
  * [Example: A Django App with a Postgres Database](#example-a-django-app-with-a-postgres-database)
* [Capability Lifecycle](#capability-lifecycle)
  * [Ensure Function](#ensure-function)
  * [Release Function](#release-function)
  * [Relation to the Existing Ensure and Release Functions](#relation-to-the-existing-ensure-and-release-functions)
* [Origin of Reconciliation](#origin-of-reconciliation)
* [Instance Configuration](#instance-configuration)
  * [Config Passthrough](#config-passthrough)
  * [Config Abstraction](#config-abstraction)
  * [Module Bypass Instance Deployment](#module-bypass-instance-deployment)
* [Machine Workloads](#machine-workloads)
* [Developing a Support Service Module](#developing-a-support-service-module)
* [Migration](#migration)
* [Open Questions](#open-questions)
* [Code Map](#code-map)

## Context

Threeport treats support services as application dependencies, alongside
cloud infrastructure, container orchestration and managed services (see
[Dependencies](../../docs/concepts/dependencies.md)). Applications need support
services for network connectivity, TLS termination, DNS record management,
secrets, metrics, log aggregation and databases.

Support services are workloads. cert-manager, External Secrets Operator,
external-dns, the CloudNativePG (CNPG) operator and the LGTM stack (Loki,
Grafana, Tempo, Mimir) all run the same way as any other workload. What makes
them support services is the role they play: they serve a primary workload,
the business-critical app that a team delivers to its customers.

Threeport already orchestrates primary workloads through modules such as
`django-threeport-module`, `nuxt-threeport-module` and
`qleet-threeport-module`. Support services use the same module system. A
support service module differs from a primary workload module in two ways:

* It usually deploys a **capability**, such as an operator, before it can
  deploy **instances** of the service.
* It feeds results, such as a database connection string, back to the
  primary workload that uses the service.

## Terms

| Term | Meaning |
|---|---|
| Support service | A workload that serves a primary workload, for example ingress, DNS, TLS certificates, secrets, observability or a database. |
| Support service module | A Threeport module that delivers one implementation of a support service, for example Postgres with CNPG. |
| Capability | The workload that makes instances possible, usually an operator. For Postgres, the CNPG operator. |
| Instance | One deployment of the service for a primary workload. For Postgres, one database, created from a CNPG `Cluster` or `Database` resource. |
| Ensure Function | Reconciler logic that deploys the capability if it doesn't exist. It runs before an instance is created. |
| Release Function | Reconciler logic that removes the capability if no instances remain. It runs after an instance is deleted. |
| Feedback mechanism | Fields on the module's instance object that the module controller fills in once the instance is deployed, such as a connection string. |
| Origin of reconciliation | The first component in a chain of reconcilers whose own resources nothing reconciles from inside Kubernetes. |
| Config passthrough | An instance field that accepts the capability's custom resource as written. |
| Config abstraction | Simplified instance fields that the module renders into the capability's custom resource. |
| Module bypass instance deployment | An instance created without the module, for example a CNPG `Cluster` resource put in a `KubernetesWorkloadDefinition` or applied straight to the Kubernetes API. |

## Current State

Today, support services are defined in core Threeport and deployed with SSO.

Core Threeport defines an API object pair for each support service, for
example `GatewayDefinition` and `GatewayInstance` for ingress, and
`DomainNameDefinition` and `DomainNameInstance` for DNS (both in
`pkg/api/v0/gateway.go`). Secrets (`pkg/api/v0/secret.go`) and observability
(`pkg/api/v0/observability.go`) follow the same pattern. Their reconcilers run
in core controllers such as the gateway, secret and observability controllers.

SSO (`github.com/nukleros/support-services-operator`, documented in
[Support Services Operator](../support-services-operator.md)) is a Kubernetes
operator that installs capabilities. Each capability it can install has a
custom resource: `IngressComponent`, `CertificatesComponent`,
`SecretsComponent`, `StorageComponent` and `DatabaseComponent`. The
kubernetes-runtime controller installs SSO on every Kubernetes runtime,
whether or not anything there uses it.

When a support service instance needs a capability, its reconciler calls an
Ensure function in `pkg/supportservices/component.go`, for example
`EnsureIngressComponent`. The Ensure function creates a
`KubernetesWorkloadInstance` that holds the `*Component` resource, records the
workload's ID on the runtime (`KubernetesRuntimeInstance.IngressComponentInstanceID`)
and records a `requires` relationship from the support service instance to the
workload. SSO then installs the capability, for example Kong and external-dns
for ingress. When the instance is deleted, the matching Release function drops
its `requires` relationship and deletes the workload once no other instance
requires it.

```mermaid
flowchart LR
    gwi["GatewayInstance<br/>(core object)"]
    gwc["Gateway controller<br/>(core)"]
    kwi["KWI holding an<br/>IngressComponent"]
    sso["SSO<br/>(installed on every runtime)"]
    cap["Kong, external-dns"]

    gwi --> gwc
    gwc -->|"EnsureIngressComponent"| kwi
    kwi -->|"applied to the runtime"| sso
    sso -->|"installs"| cap
```

This model has two problems:

* **Core Threeport has to grow for every implementation.** Ingress alone has
  many implementations: the Nginx ingress controller, Envoy Gateway, Kong,
  Contour and others. Supporting a new one means a PR to core Threeport, and
  core gains code that few users run.
* **SSO is a bottleneck.** Supporting a new implementation also means a PR to
  SSO. SSO was a convenient way to manage a hand-picked set of capabilities,
  but it doesn't fit independently developed modules.

[ADR 0002](adrs/0002-remove-support-services-from-core.md) and
[ADR 0003](adrs/0003-retire-support-services-operator.md) record the decisions
that follow from these problems.

## System Overview

Each support service implementation is a module. A Postgres module that uses
CNPG, an Envoy Gateway module and a cert-manager module would each be a
separate repo, built with the Threeport SDK and installed into a control plane
like any other module. Core Threeport keeps no support service objects and
installs no support service components.

A support service module deploys everything through core Threeport workload
objects ([ADR 0004](adrs/0004-support-service-modules-use-workload-objects.md)):

* The **capability**, usually with a `HelmWorkloadInstance`, since most
  operators publish a Helm chart.
* Each **instance**, usually with a `KubernetesWorkloadInstance` that holds
  the custom resource the capability operator reconciles.

The core workload controllers deploy those workloads to the runtime, and the
capability operator reconciles the instances from there.

```mermaid
flowchart LR
    user["tptctl + module plugins<br/>or any API client"]

    subgraph cp["Threeport control plane"]
        coreApi["Threeport API"]
        subgraph pg["Postgres module"]
            pgApi["Module API<br/>PostgresDefinition<br/>PostgresInstance"]
            pgCtl["Postgres controller<br/>Ensure and Release Functions"]
        end
        subgraph dj["Django module"]
            djApi["Module API<br/>DjangoDefinition<br/>DjangoInstance"]
            djCtl["Django controller"]
        end
        coreCtl["Core workload controllers"]
    end

    subgraph rt["Kubernetes runtime"]
        cnpg["CNPG operator<br/>(capability)"]
        db["Postgres database<br/>(instance)"]
        app["Django app<br/>(primary workload)"]
    end

    user --> coreApi
    coreApi --> pgApi
    coreApi --> djApi
    pgCtl -->|"HelmWorkloadInstance for CNPG<br/>KWI for a CNPG Cluster"| coreApi
    djCtl -->|"PostgresInstance<br/>KWD and KWI for the app"| coreApi
    coreCtl -->|"deploys"| cnpg
    coreCtl -->|"deploys"| app
    cnpg -->|"reconciles"| db
    app -->|"connects with the<br/>connection string"| db
```

The arrows from the controllers to the Threeport API are simplified: module
controllers learn about changes from NATS notifications, as described in
[Threeport Modules](modules.md#system-overview).

## Capabilities and Instances

The capability is the mechanism that makes instances possible. Deploying the
CNPG operator deploys the capability. Using the CNPG operator to create a
Postgres database deploys an instance.

Not every support service module deploys a capability. A capability is
preferred for complex services, but some services have no widely used
operator. The LGTM stack has operators for some of its parts, but most teams
install it with Helm charts. An LGTM module could skip the capability and
deploy each instance as a set of `HelmWorkloadInstance` objects.

| Support service | Capability | Instance |
|---|---|---|
| Postgres | CNPG operator, as a `HelmWorkloadInstance` | A CNPG `Cluster` or `Database` resource, in a `KubernetesWorkloadInstance` |
| TLS certificates | cert-manager | An `Issuer` and `Certificate` resource |
| Secrets | External Secrets Operator | An `ExternalSecret` resource |
| DNS | external-dns | A `DNSEndpoint` resource, or annotations on the app's Service or Ingress |
| Observability (LGTM) | None | `HelmWorkloadInstance` objects for Loki, Grafana, Tempo and Mimir |

In every case the module deploys through Threeport workload objects. It does
not apply resources to the Kubernetes API itself. Threeport is a workload
orchestrator, and capabilities and instances are workloads, so each module
uses Threeport to deploy them. See
[ADR 0004](adrs/0004-support-service-modules-use-workload-objects.md).

A module may still read from a runtime's Kubernetes API where Threeport has no
record of what it needs: the [Release Function](#release-function) counts
instances there, and the [feedback mechanism](#feedback-mechanism) may read a
Secret the capability operator wrote. A module controller builds a client for
the runtime with `kube.GetClient` (`pkg/kube/v0`), as the Django module does
in `internal/django/secret.go`.

## Feedback Mechanism

A primary workload almost always needs something back from its support
service. Once a Postgres database is provisioned, the app needs its connection
string.

The module returns these values on its instance object. A `PostgresInstance`,
for example, has a field for the connection string. When the database is
ready, the Postgres controller writes the value to that field. The user, or
the controller of a primary workload module, reads it and configures the
workload that uses the database.

Guidelines for feedback fields:

* Fill them in only when the instance is ready to use. A consumer that finds
  the field empty requeues and checks again.
* Tag a field that holds a credential, such as a connection string with a
  password, with `encrypt:"true"`, as core objects do for secret values.
* Take the value from where the capability publishes it. CNPG, for example,
  writes the app user's credentials and connection URI to a Secret named
  `<cluster>-app`.

The feedback mechanism is the contract between a support service module and
the modules that use it. A primary workload module depends on the support
service module's API objects and Go client, not on how the service is
deployed.

### Example: A Django App with a Postgres Database

This is how a Django module could use a Postgres module. Today the Django
module renders its own Postgres manifests. This example shows the pattern
this architecture enables.

```mermaid
sequenceDiagram
    participant D as Django controller
    participant C as Threeport API
    participant P as Postgres controller
    participant K as Core workload controllers
    participant R as Kubernetes runtime

    D->>C: create PostgresInstance (proxied to the Postgres module API)
    C-->>P: notification: PostgresInstance created
    P->>P: Ensure Function: CNPG capability exists on this runtime?
    P->>C: no: create HelmWorkloadInstance for CNPG
    K->>R: install the CNPG operator
    P->>C: create KWI with a CNPG Cluster resource
    K->>R: apply the Cluster resource
    R->>R: CNPG operator provisions Postgres
    P->>R: read the <cluster>-app Secret
    P->>C: write ConnectionString to the PostgresInstance
    D->>C: get PostgresInstance (requeue until ConnectionString is set)
    D->>C: create KWI for the Django app with the connection string
```

## Capability Lifecycle

A capability is deployed on a runtime when instances there first need it, and
removed when they no longer do
([ADR 0005](adrs/0005-deploy-capabilities-on-demand.md)):

* **Module installed:** nothing is deployed. Installing a module adds its API
  and controller to the control plane only.
* **First instance requested on a runtime:** the Ensure Function deploys the
  capability, and the instance is created after it.
* **Last instance on a runtime removed:** the Release Function removes the
  capability.

A team may install a standard set of modules in every environment and use
only some of them in a given environment. With this lifecycle, an unused
module leaves no operator running in that environment's clusters.

```mermaid
flowchart TD
    created["Instance created"] --> ensure{"Capability workload<br/>on this runtime?"}
    ensure -->|"no"| deploy["Create capability workload<br/>(e.g. HelmWorkloadInstance)"]
    deploy --> requeue1["Requeue until it is reconciled"]
    requeue1 --> ensure
    ensure -->|"yes, reconciled"| instance["Create instance workload<br/>(e.g. KWI with the custom resource)"]
    instance --> feedback["Write feedback fields<br/>when the instance is ready"]

    deleted["Instance deleted"] --> remove["Delete instance workload"]
    remove --> release{"Any qualifying resources<br/>left on the runtime?"}
    release -->|"yes"| keep["Keep the capability"]
    release -->|"no"| drop["Delete capability workload"]
```

### Ensure Function

The Ensure Function runs at the start of an instance's `Created` and
`Updated` reconciles, before the instance workload is created or changed. It:

1. Looks up the capability workload for the instance's runtime by name, for
   example `cnpg-<runtime-name>`.
2. Creates the workload if it doesn't exist.
3. Requeues until the workload is reconciled. Until then, the capability's
   custom resource definitions may not exist and the instance can't be
   created.
4. Does nothing if the workload exists and is reconciled.

Because a requeued reconcile runs again from the start, the Ensure Function
must be idempotent, as every reconciler step must be (see
[Write the Reconcilers](modules.md#4-write-the-reconcilers)).

### Release Function

The Release Function runs at the end of an instance's `Deleted` reconcile,
after the instance workload is deleted. It:

1. Lists the qualifying resources on the runtime's Kubernetes API, for
   example every CNPG `Cluster` resource in every namespace.
2. Does nothing if any remain.
3. Deletes the capability workload if none remain.

The Release Function counts resources in the cluster, not instance objects in
the module's database. Instances created by
[module bypass instance deployment](#module-bypass-instance-deployment) have no
module object, and the capability must not be removed from under them.

The Release Function runs only when a module instance is deleted. If the
instances left on a runtime are module bypass instances, the module gets no
notification when they are deleted later. The capability then stays deployed
until a module instance on that runtime is next deleted. This errs on the safe
side: an unused capability costs compute, but a capability removed too early
breaks the instances that use it. How modules detect these later deletions is
an [open question](#open-questions).

The instance workload must be fully removed before the Release Function
counts, or the instance being deleted counts as one that remains. If its
resource is still terminating, the Release Function requeues.

### Relation to the Existing Ensure and Release Functions

Core Threeport already uses Ensure and Release functions for SSO components
in `pkg/supportservices/component.go`. The support service module functions
keep the same names and the same roles so the pattern stays recognizable:

| | Existing functions (`pkg/supportservices`) | Support service module functions |
|---|---|---|
| Ensure | Creates a KWI with an SSO `*Component` resource if the runtime has none. Requeues until it is reconciled. | Creates the capability workload, usually a `HelmWorkloadInstance`, if the runtime has none. Requeues until it is reconciled. |
| Release | Deletes the component workload when no core object has a `requires` relationship to it. | Deletes the capability workload when no qualifying resources remain on the runtime. |
| Tracks users with | `*ComponentInstanceID` fields on `KubernetesRuntimeInstance` and `requires` relationships in the Threeport database | Resources in the runtime's Kubernetes API |

The main difference is how users of a capability are counted. The existing
functions can rely on the Threeport database because only core objects use
SSO components. A support service module can't, because anyone can create
instances without it.

## Origin of Reconciliation

Every system that runs on Kubernetes has an origin of reconciliation: the
first component in its chain of reconcilers. Nothing inside Kubernetes
reconciles the origin's own resources. If its Deployment is changed or
deleted, no controller puts it back. Whoever installed it, a person or an
external system, is responsible for it.

With SSO, the chain looks like this:

```mermaid
flowchart LR
    ext["Threeport kubernetes-runtime<br/>controller (installs SSO)"] --> sso["SSO<br/>(origin of reconciliation)"]
    sso --> op["Capability operator<br/>e.g. CNPG"]
    op --> inst["Instances<br/>e.g. Postgres databases"]
```

SSO is the origin of reconciliation, and it reconciles the capability
operators. Another layer could be added, such as a Threeport operator that
installs SSO, but that only moves the origin up one level.

With support service modules, the capability operator is the origin of
reconciliation. The module installs it through a Threeport workload object,
just as Threeport installs SSO today:

```mermaid
flowchart LR
    mod["Support service module<br/>(HelmWorkloadInstance)"] --> op["Capability operator<br/>(origin of reconciliation)"]
    op --> inst["Instances"]
```

A shared SSO makes little sense once each support service is its own module.
Independently developed modules would all depend on SSO and need SSO changes
to add capabilities. An SSO equivalent for each module would be a Kubernetes
operator that installs a single operator, which adds complexity without
adding value. See [ADR 0003](adrs/0003-retire-support-services-operator.md).

## Instance Configuration

### Config Passthrough

Every support service module accepts the capability's custom resource as
written, as an instance config option
([ADR 0006](adrs/0006-config-passthrough-for-instances.md)). This gives users
the full configurability of the capability operator. For example, with CNPG:

```yaml
PostgresDefinition:
  Name: dev-postgres
  YAMLDocument: |
    apiVersion: postgresql.cnpg.io/v1
    kind: Database
    metadata:
      name: database-sample
    spec:
      name: database-sample
      owner: app
      cluster:
        name: cluster-sample
```

### Config Abstraction

A module may also offer simplified fields that it renders into the custom
resource. This is optional but recommended. For example:

```yaml
PostgresDefinition:
  Name: dev-postgres
  Type: database # one of [database, cluster]
```

Users get the convenience of the abstraction where it fits, and the full
configuration of the underlying operator where they need it.

Passthrough and abstraction are mutually exclusive. An instance uses one or
the other, and config validation rejects a config that sets both.

### Module Bypass Instance Deployment

Once a capability is deployed, nothing stops anyone from creating instances
without the module. With the CNPG operator running, a user can put a CNPG
`Cluster` or `Database` resource in the `YAMLDocument` of a
`KubernetesWorkloadDefinition`, or apply it to the Kubernetes API directly.
This is a module bypass instance deployment.

Threeport doesn't try to prevent it. Even if Threeport blocked it, anyone could
go around Threeport to the Kubernetes API. Instead, the architecture allows
for it:

* The Release Function counts instances in the cluster, not in the module's
  database. See [Release Function](#release-function).
* A user or module that bypasses the support service module gets no feedback
  from it. It needs its own way to get details such as a connection string.
* If a bypass deployment is the first instance on a runtime, the capability
  isn't there yet. The Kubernetes API will most likely reject the resource
  because the operator's custom resource definition doesn't exist.

## Machine Workloads

Not everything runs on Kubernetes. When a support service can be installed
directly on physical or virtual machines, the same module handles both
Kubernetes and machine installation. A Postgres module, for example, would
manage databases on both runtime types through one `PostgresInstance` object.

On a machine runtime, the module uses `MachineWorkloadDefinition` and
`MachineWorkloadInstance` objects (`pkg/api/v0/machine_workload.go`), which
run create, update and delete scripts on the machine. The same concepts
apply: a capability, such as the Postgres server package, and instances, such
as databases on that server, each with Ensure and Release Functions.

## Developing a Support Service Module

A support service module is built the same way as any module (see
[Developing a Module with the SDK](modules.md#developing-a-module-with-the-sdk)).
In addition:

1. **Define a Definition and Instance pair** in the SDK config, for example
   `PostgresDefinition` and `PostgresInstance`, both `Reconcilable`.
2. **Add the instance fields:**
   * The Kubernetes runtime (or machine runtime) to deploy to.
   * A config passthrough field that holds the custom resource, such as
     `YAMLDocument`. This is required.
   * Config abstraction fields, if the module offers them. Validation rejects
     an instance that sets both these and the passthrough field.
   * Feedback fields, such as `ConnectionString`, filled in by the controller.
   * Foreign keys to the core workload objects the controller creates, tagged
     `relationship:"owns"`.
3. **Write the instance reconcile functions:**
   * `Created` and `Updated`: run the Ensure Function, create or update the
     instance workload, then write the feedback fields once the instance is
     ready, requeuing until it is.
   * `Deleted`: delete the instance workload, treating "not found" as success,
     wait until it is gone, then run the Release Function.
4. **Pin the capability version** in the module, for example the Helm chart
   version for the operator, so each module release deploys a known version.

## Migration

| Today | Target |
|---|---|
| Support service objects in core: `GatewayDefinition`, `GatewayInstance`, `DomainNameDefinition`, `DomainNameInstance`, `SecretDefinition`, `SecretInstance` and the observability objects | One module per support service implementation, each with its own objects |
| Support service reconcilers in core controllers (`internal/gateway`, `internal/secret`, `internal/observability`) | Reconcilers in each module's controller |
| SSO installed on every Kubernetes runtime by the kubernetes-runtime controller | No SSO. Each module installs its capability when it is first needed. |
| Ensure and Release functions for SSO components in `pkg/supportservices` | Ensure and Release Functions in each module |
| `*ComponentInstanceID` fields on `KubernetesRuntimeInstance` | Removed. Modules count instances in the cluster. |
| Primary workload modules render their own supporting services, such as the Django module's Postgres | Primary workload modules can create support service instances and read their feedback fields |

## Open Questions

* **Concurrent Ensure and Release.** The reconciler locks each instance
  object, not the capability. If one instance's Release Function counts zero
  resources while another instance's Ensure Function finds the capability
  present, the capability can be deleted from under the new instance. Modules
  need a way to serialize Ensure and Release for each runtime.
* **Deleted bypass instances.** When the last instances on a runtime are
  module bypass instances, their deletion triggers no Release Function, and
  the unused capability stays deployed. Modules could watch the qualifying
  resources on each runtime, or check again on a schedule.
* **Shared interfaces across implementations.** Several modules may implement
  the same kind of service, for example ingress with Kong or Envoy Gateway. It
  is not yet decided whether modules of one kind share a common object shape,
  so that a primary workload module can use any of them.
* **Reading from runtimes.** Modules read the Kubernetes API directly to count
  instances and to collect feedback. Core Threeport could offer this through
  its API instead, so that modules don't need runtime credentials.
* **Migration order.** Which core support service objects move to modules
  first, and how existing deployments that use SSO move over.

## Code Map

The target architecture lives in module repos. This is the current
implementation that it replaces, all in threeport/threeport:

| Concern | Location |
|---|---|
| Support service API objects | `pkg/api/v0/gateway.go`, `secret.go`, `observability.go` |
| Support service fields on other objects | `pkg/api/v0/support_service.go`, `kubernetes_runtime.go` |
| Support service reconcilers | `internal/gateway/`, `internal/secret/`, `internal/observability/` |
| Ensure and Release functions for SSO components | `pkg/supportservices/component.go` |
| SSO component manifests | `pkg/supportservices/*_component.go` |
| SSO install on each runtime | `pkg/threeport-installer/v0/support_services.go`, `internal/kubernetes-runtime/v0_kubernetes_runtime_instance.go` |
| Runtime Kubernetes client for modules | `pkg/kube/v0` (`GetClient`) |
| Core workload objects modules deploy with | `pkg/api/v0/kubernetes_workload.go`, `helm_workload.go`, `machine_workload.go` |
