# ADR 0005: Deploy Capabilities on Demand

* Status: Accepted
* Date: 2026-12-13

## Context

A support service module deploys a capability, such as the CNPG operator, so
that it can deploy instances, such as Postgres databases (see
[Threeport Support Services](../support-services.md#capabilities-and-instances)).
This ADR decides when the capability is deployed and when it is removed.

Teams often install a standard set of modules in every Threeport control
plane, but use only some of them in a given environment. A capability that
nothing uses still takes compute in every cluster it runs in.

Instances can also be created without the module. Once the CNPG operator is
running, anyone can create a CNPG `Cluster` resource through a
`KubernetesWorkloadDefinition` or directly in the Kubernetes API. This is a
module bypass instance deployment. Threeport can't prevent it, because the
Kubernetes API can always be reached without Threeport.

Core Threeport already uses Ensure and Release functions for SSO components
(`pkg/supportservices/component.go`). Ensure functions create a component's
workload when a support service instance first needs it. Release functions
delete it when no core object requires it, counting `requires` relationships
in the Threeport database.

## Considered Options

### Option 1: Deploy the Capability When the Module Is Installed

The module installer deploys the capability to the runtimes it manages.

Pros:

* Instances can be created right away, with no wait for the capability.
* Module bypass instance deployments work from the start.

Cons:

* Unused capabilities run in every cluster.
* The module installer must know which runtimes to deploy to, including ones
  added later.

### Option 2: Deploy on First Use, Never Remove

An Ensure Function deploys the capability when the first instance is
requested on a runtime. The capability stays after that.

Pros:

* No capability runs on a runtime that has never used it.
* No need to count instances.

Cons:

* A capability that is no longer used keeps running.

### Option 3: Deploy on First Use, Remove When Unused

An Ensure Function deploys the capability when the first instance is
requested on a runtime. A Release Function removes it when the last instance
on that runtime is deleted.

Pros:

* A capability runs only where and while it is used.
* Uses the Ensure and Release pattern already established in Threeport.

Cons:

* The first instance on a runtime waits for the capability to deploy.
* The Release Function must count instances correctly, including ones the
  module didn't create.
* A module bypass instance deployment fails if it is the first instance on a
  runtime, because the capability's custom resource definitions don't exist
  yet.

## Decision

We chose Option 3: deploy a capability when it is first needed, and remove it
when it is no longer used.

* Installing a module deploys no capability and no instance.
* Before creating an instance, the reconciler runs an **Ensure Function**. If
  the capability workload doesn't exist on the instance's runtime, it deploys
  it and requeues until it is reconciled. If it exists, it does nothing.
* After deleting an instance, the reconciler runs a **Release Function**. If
  no other instances remain on the runtime, it removes the capability
  workload.

The Release Function counts instances by listing qualifying resources in the
runtime's Kubernetes API, for example every CNPG `Cluster` resource. It does
not count the module's own instance objects, because module bypass instance
deployments have none.

## Consequences

* Each support service module implements an Ensure Function and a Release
  Function, using the names and roles of the existing functions in
  `pkg/supportservices`.
* Unlike the existing functions, a module's Release Function reads the
  runtime's Kubernetes API, so the module needs credentials for the runtime.
* The Release Function must wait until the deleted instance's resources are
  gone before it counts, or the instance being deleted counts as one that
  remains.
* The reconciler locks each instance, not the capability. Modules need a way
  to keep a Release Function on one instance from removing a capability that
  another instance's Ensure Function just found. This is still open.
* The Release Function runs only when a module instance is deleted. If the
  last instances on a runtime are module bypass instances, deleting them
  triggers no Release Function, and the capability stays deployed until a
  module instance there is next deleted. How modules detect these deletions
  is still open.
* Users who create instances without the module must make sure the
  capability is already deployed.
