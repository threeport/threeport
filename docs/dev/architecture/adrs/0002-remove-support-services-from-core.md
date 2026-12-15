# ADR 0002: Remove Support Services from Core Threeport

* Status: Accepted
* Date: 2026-12-13

## Context

Support services are workloads that serve a primary workload, such as
ingress, DNS, TLS certificates, secrets, observability and databases. See
[Threeport Support Services](../support-services.md).

Today, core Threeport defines the API objects and reconcilers for each
support service. For example, `GatewayDefinition` and `GatewayInstance`
define an ingress gateway, and `DomainNameDefinition` and `DomainNameInstance`
define DNS management (both in `pkg/api/v0/gateway.go`).

Each support service has many implementations. Ingress and gateways alone
include the Nginx ingress controller, Envoy Gateway, Kong, Contour and many
others. Users often prefer a particular implementation. With support services
in core:

* Adding an implementation requires a PR to core Threeport.
* Core Threeport grows with every implementation, including ones few users
  run.
* Core Threeport can only ever include a select number of implementations.
  Edge cases and special implementations have nowhere to go.

Threeport modules already let developers add API objects and controllers to a
running control plane from their own repos (see
[ADR 0001](0001-control-plane-modules.md)).

## Considered Options

### Option 1: Keep Support Services in Core Threeport

Add implementations to core Threeport as users ask for them.

Pros:

* No new architecture. Support services keep working as they do today.
* Implementations are reviewed and released with core Threeport.

Cons:

* Every new implementation needs a PR to core Threeport and waits for a core
  release.
* Core Threeport gets bigger and harder to maintain with each implementation.
* Implementations that core developers don't accept can't be added at all.

### Option 2: Move Each Support Service Implementation to a Module

Remove support service objects and reconcilers from core Threeport. Deliver
each implementation, for example Postgres with CNPG or ingress with Envoy
Gateway, as a Threeport module.

Pros:

* Anyone can add an implementation without changing core Threeport.
* Core Threeport stays focused on workload orchestration.
* Users install only the support service modules they use.
* Core Threeport developers build support services the same way third-party
  developers do.

Cons:

* Existing support services must be moved out of core and into modules.
* Each module adds an API server and a controller to the control plane.
* Modules for the same kind of service may expose different objects, so a
  primary workload module may need to support each one it works with.

## Decision

We chose Option 2: each support service implementation is a Threeport
module, and core Threeport defines no support service objects.

Threeport can only ever include a few implementations in core. Modules let
users add the rest with little friction, and building our own support
services as modules keeps us on the same path as everyone else.

## Consequences

* The support service objects, reconcilers and supporting code in core
  Threeport (`pkg/api/v0/gateway.go`, `secret.go`, `observability.go`,
  `pkg/supportservices`, and the related controllers) are moved to modules
  and then removed.
* Support service modules are built with the Threeport SDK, like primary
  workload modules.
* Primary workload modules use support services through the support service
  module's API objects and Go client.
* How modules for the same kind of service relate to each other, such as a
  shared object shape, is still open.
