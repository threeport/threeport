# ADR 0001: Control Plane Modules

* Status: Accepted
* Date: 2024-12-13

## Context

Threeport modules are built with the Threeport SDK. This ADR decides how a
module adds its own API objects to a running Threeport control plane.

The Threeport SDK must support the following:

* Modules are developed in their own repo, outside the threeport/threeport
  repo, and added to a running Threeport control plane.
* Any number of modules can be added, including ones that were unknown when
  the core Threeport control plane was deployed.

These requirements have three implications:

* The Threeport API needs a namespacing mechanism that prevents naming
  collisions between API objects. For example, if two modules in the same
  control plane each include an object called `FancyWorkload`, both route
  paths are `[base]/v1/fancy-workload` and collide. A namespace prefix for
  each module prevents this. These namespaces are global, so they should use
  domain names to be unique, for example
  `[base]/acmecorp.com/v1/fancy-workload` and
  `[base]/fancy.com/v1/fancy-workload`.
* The Threeport API database schema must be updated to include the module's
  objects.
* The Threeport API must be extended with routes, handlers, NATS subjects and
  so on to handle requests for module objects.

## Considered Options

### Option 1: Dynamically Extend the Core Threeport API

Each module includes a dynamic API updater. The updater calls an endpoint on
the Threeport API and tells it everything it needs to add (see the
implications above) to manage the module's objects.

> Note: The diagrams in this ADR use the term "extension" instead of
> "module." They were created before extensions were renamed to modules.

![Dynamic Extensions of API](../../img/ThreeportExtensionArch01.png)

The Threeport Module Controller is deployed with two init containers:

1. The Module DB Migrator calls the database to update the schema for the new
   object.
2. The Dynamic API Updater calls the Threeport API with the instructions and
   parameters it needs to handle the module's objects.

Pros:

* The control plane's runtime environment changes very little. Only one pod,
  for the Threeport Module Controller, is added.

Cons:

* Adding all of this logic to the core Threeport API is very complex. Custom
  logic, such as pre-create gorm hooks, would be especially hard to add.

### Option 2: Add an API Server for Each Module

Each module adds a dedicated Module API. The Threeport API proxies all
requests for the module's objects to the Module API. The Module API has its
own DB migrator and follows the same architecture as the core Threeport API.
It registers the routes it needs with NATS (where naming collisions could
also be a problem) and sends notifications the same way the core Threeport API
does.

![Dedicated Module API Server](../../img/ThreeportExtensionArch02.png)

The DB Migrator and the Dynamic API Updater are init containers on the Module
API pod. The DB Migrator updates the schema at deploy time. The Dynamic API
Updater tells the Threeport API which route prefixes to proxy and the endpoint
to proxy them to.

Pros:

* The dynamic updates to the core Threeport API are much simpler. They only
  need the routes to proxy and the proxy destination.
* The module repo is much simpler to implement. SDK code generation for the
  module's API server can reuse much of the core Threeport API server's code
  generation.

Cons:

* Every module adds another API server deployment to the control plane. This
  adds delivery and management overhead.

## Decision

We chose Option 2: each module adds its own API server.

Its main advantage is simplicity, both in the core Threeport API and in
module repos, and that outweighs the cost of an extra deployment for each
module.

The core Threeport API proxies module routes to each module's API server
through the module router (`pkg/api/v0/module_router.go`).

## Consequences

* The core Threeport API changes only to register and proxy routes. It does
  not take on module-specific logic.
* The SDK generates each module's API server, DB migrator and controller,
  reusing core Threeport's code generation.
* Each module adds an API server deployment to the control plane, which adds
  to the work of delivering and running it.
* Modules still need unique route prefixes and NATS subjects to avoid
  collisions with each other.
