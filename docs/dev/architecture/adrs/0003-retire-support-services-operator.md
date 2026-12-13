# ADR 0003: Retire the Support Services Operator

* Status: Accepted
* Date: 2026-12-13

## Context

The Support Services Operator (SSO) is a Kubernetes operator that installs
capabilities: the operators and controllers that support services need, such
as cert-manager, external-dns, External Secrets Operator and the CNPG
operator. Each capability has an SSO custom resource, such as
`IngressComponent` or `DatabaseComponent`. Threeport installs SSO on every
Kubernetes runtime, and core reconcilers create `*Component` resources when a
support service needs a capability. See
[Support Services Operator](../../support-services-operator.md).

Every system that runs on Kubernetes has an origin of reconciliation: the
first component in its chain of reconcilers, whose own resources nothing
reconciles from inside Kubernetes. If its Deployment is changed, nothing in
the Kubernetes API restores it. Whoever installed it, a person or an external
system, is responsible for it.

Today, SSO is the origin of reconciliation. SSO reconciles the capability
operators, and the capability operators reconcile the support service
instances.

[ADR 0002](0002-remove-support-services-from-core.md) moves each support
service implementation into its own module. This ADR decides where the origin
of reconciliation sits once it does.

## Considered Options

### Option 1: Keep SSO, Shared by All Modules

Support service modules create SSO `*Component` resources, and SSO installs
the capabilities.

Pros:

* SSO already exists and supports several capabilities.
* A capability is installed once per cluster however many modules use it.

Cons:

* Adding a capability needs a PR to SSO, so SSO becomes a bottleneck for
  independently developed modules.
* Every module depends on a shared component it doesn't control.

### Option 2: Add a Threeport Operator That Installs SSO

A new Threeport operator installs and reconciles SSO.

Pros:

* SSO itself is reconciled from inside Kubernetes.

Cons:

* The new operator becomes the origin of reconciliation. The problem moves up
  one level and isn't solved.
* It adds a layer, and keeps the SSO bottleneck of Option 1.

### Option 3: An SSO-Style Operator for Each Module

Each support service module ships its own operator that installs its
capability.

Pros:

* No shared component. Modules are independent.

Cons:

* Each module needs a Kubernetes operator whose only job is to install one
  other operator. The extra layer adds complexity without adding value.

### Option 4: Modules Install Capabilities with Threeport Workload Objects

Each support service module installs its capability directly, using a
Threeport workload object such as a `HelmWorkloadInstance`. The capability
operator is the origin of reconciliation.

Pros:

* No shared component and no extra operator.
* Modules are developed independently with little friction.
* Capabilities are installed the same way as any other workload Threeport
  manages.

Cons:

* Two modules that use the same capability, for example two modules that
  both use cert-manager, could each try to install it.
* The existing SSO capabilities must be reimplemented in modules.

## Decision

We chose Option 4: retire SSO. Each support service module installs its
capability with Threeport workload objects, and the capability operator,
where there is one, is the origin of reconciliation.

SSO made sense when core Threeport managed a hand-picked set of support
services. With each support service in its own module, a shared SSO adds
friction, and an SSO for each module adds a layer that does nothing a
workload object can't.

## Consequences

* Threeport no longer installs SSO on Kubernetes runtimes. The SSO install in
  `pkg/threeport-installer/v0/support_services.go` and the kubernetes-runtime
  controller is removed.
* The `*Component` resources and the code that creates them
  (`pkg/supportservices`) are removed.
* Each module pins and installs its own capability version (see
  [ADR 0004](0004-support-service-modules-use-workload-objects.md)).
* Capability operators run without an operator above them. If one is changed
  or deleted outside Threeport, Kubernetes doesn't restore it.
* Modules that share a capability need to coordinate so they don't install
  it twice.
* [Support Services Operator](../../support-services-operator.md) is updated
  or removed once SSO is retired.
