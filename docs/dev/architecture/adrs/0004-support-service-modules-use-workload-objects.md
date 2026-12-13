# ADR 0004: Support Service Modules Deploy with Threeport Workload Objects

* Status: Accepted
* Date: 2026-12-13

## Context

A support service module deploys two kinds of workloads (see
[Threeport Support Services](../support-services.md#capabilities-and-instances)):

* The **capability**, the mechanism that makes instances possible. For
  Postgres, this is the CNPG operator.
* **Instances** of the service. For Postgres, these are databases, created
  from CNPG `Cluster` or `Database` resources.

Some modules deploy no capability. An LGTM observability module, for example,
may deploy each instance from Helm charts, since there is no widely used
operator for the whole stack.

Threeport is a workload orchestrator. It deploys Kubernetes manifests with
`KubernetesWorkloadDefinition` and `KubernetesWorkloadInstance`, Helm charts
with `HelmWorkloadDefinition` and `HelmWorkloadInstance`, and scripts on
machines with `MachineWorkloadDefinition` and `MachineWorkloadInstance`. This
ADR decides how support service modules deploy their capabilities and
instances.

## Considered Options

### Option 1: Modules Apply Resources to Kubernetes Directly

The module controller builds a Kubernetes client for the runtime and applies
the capability and instance resources itself.

Pros:

* Fewer steps between the module and the cluster.
* The module has full control over how resources are applied.

Cons:

* Each module reimplements what Threeport's workload controllers already do:
  applying resources, tracking them, updating and deleting them.
* Workloads deployed this way are invisible to Threeport, so users can't see
  or manage them through Threeport.
* It works only for Kubernetes. Machine runtimes need a separate approach.

### Option 2: Modules Use Threeport Workload Objects

The module controller creates core Threeport workload objects for the
capability and for each instance, and the core workload controllers deploy
them.

Pros:

* Capabilities and instances are workloads, and Threeport is the workload
  orchestrator. The module uses Threeport for what Threeport does.
* Every module deploys the same way, and every deployed workload is visible
  and managed in Threeport.
* The same approach covers Kubernetes and machine runtimes.

Cons:

* The module waits on core workload reconciliation before it can continue,
  which adds requeues.
* Some information still has to be read from the cluster, such as a Secret
  the capability operator writes or the resources that count as instances.

## Decision

We chose Option 2: support service modules deploy capabilities and instances
with Threeport workload objects.

A typical module deploys its capability with a `HelmWorkloadInstance`, since
most operators publish a Helm chart, and each instance with a
`KubernetesWorkloadInstance` that holds the operator's custom resource. A
module may use whichever workload object fits. On machine runtimes it uses
machine workload objects.

A module does not apply resources to a runtime's Kubernetes API itself. It may
read from that API where Threeport has no record of what it needs, for example
to count instances (see [ADR 0005](0005-deploy-capabilities-on-demand.md)) or
to read a connection string the operator wrote.

## Consequences

* Module controllers use the core Go client to create workload objects, and
  record their IDs on the module's objects with `relationship:"owns"`
  foreign keys.
* Each module pins the capability version it installs, such as a Helm chart
  version.
* A module that supports both Kubernetes and machine runtimes handles both
  in one module, using the matching workload objects for each.
* Modules that read from a runtime need runtime credentials, which they get
  through `kube.GetClient` (`pkg/kube/v0`). Core Threeport could later offer
  these reads through its API.
