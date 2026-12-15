# ADR 0006: Always Offer Config Passthrough for Instances

* Status: Accepted
* Date: 2026-12-13

## Context

A support service module deploys instances through a capability operator,
usually by creating the operator's custom resource. A Postgres module that
uses CNPG, for example, creates a CNPG `Cluster` or `Database` resource for
each database. See
[Threeport Support Services](../support-services.md#instance-configuration).

Capability operators are highly configurable. A module that exposes only its
own simplified fields can cover common cases, but users with other needs
can't reach the rest of the operator's configuration. They can always work
around the module by creating the custom resource themselves, but then they
lose what the module provides, such as Ensure and Release Functions and
feedback like a connection string.

This ADR decides how users configure the instances a support service module
deploys.

## Considered Options

### Option 1: Config Abstraction Only

The module offers simplified fields and renders the custom resource from
them. For example:

```yaml
Postgres:
  Name: dev-postgres
  Type: database # one of [database, cluster]
```

Pros:

* Simple to use for common cases.
* The module controls every resource it creates.

Cons:

* Anything the module doesn't expose is out of reach, and the module must
  keep adding fields as users ask for them.

### Option 2: Config Passthrough Only

The module accepts the custom resource as written. For example:

```yaml
Postgres:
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

Pros:

* The operator's full configuration is available.
* The module doesn't need to track the operator's API.

Cons:

* Users must know the operator's custom resources, even for simple cases.

### Option 3: Config Passthrough Always, Config Abstraction Optional

Every module accepts the custom resource as written. A module may also offer
simplified fields.

Pros:

* Users get the convenience of abstraction where it fits and the full
  configuration where they need it.
* Users who need full configuration still get the module's lifecycle
  management and feedback.

Cons:

* Modules that offer both must validate that an instance uses only one.
* The module has less control over passthrough resources, so it must handle
  whatever the operator accepts.

## Decision

We chose Option 3: every support service module offers config passthrough for
its instances, such as a `YAMLDocument` field that holds the operator's custom
resource. Config abstraction is optional but recommended.

Passthrough and abstraction are mutually exclusive. Config validation rejects
an instance config that sets both passthrough and abstraction fields.

## Consequences

* Each support service module's instance object has a passthrough field.
* Modules that offer config abstraction render the same custom resource that
  a user could pass through.
* Feedback, such as a connection string, works for both kinds of
  configuration, so the module must read it from the deployed resource and
  not from its own abstraction fields.
* A module that offers config abstraction validates that each instance sets
  either the passthrough field or the abstraction fields, and rejects a config
  that sets both.
