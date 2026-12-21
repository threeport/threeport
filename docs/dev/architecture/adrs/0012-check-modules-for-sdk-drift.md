# ADR 0012: Check Modules for SDK Drift in CI

* Status: Accepted
* Date: 2026-12-15

## Context

A module repo gets most of its code from `threeport-sdk gen`, and a module only
receives SDK changes when it regenerates with a matching SDK. Nothing tells a
module developer when that hasn't happened:

* Modules pin different Threeport versions, some as pseudo-versions, and
  regenerate at different times.
* Generated code is only correct when the `threeport-sdk` binary matches the
  pinned `github.com/threeport/threeport` version. One module wrote its own
  mage target to install the matching SDK.
* Scaffolding that the SDK would now generate differently, and files under
  `ExcludeFiles`, fall behind with no warning. An excluded file can still carry
  the "do not edit" boilerplate header.
* The plugin contract that the control plane's install job depends on is
  untested, so a module can break it without noticing. See
  [Module Installers: Install Job and the Plugin Contract](../module-installers.md#install-job-and-the-plugin-contract).

This ADR decides how module drift is detected.

## Considered Options

### Option 1: Documentation and Release Notes

Tell module developers to regenerate on each Threeport release.

Pros:

* No tooling.

Cons:

* Relies on people noticing, which is how the modules drifted.

### Option 2: A Check in the SDK, Run in CI

`threeport-sdk gen --check` compares what the SDK would generate with the
repo. The SDK generates a mage target that installs the matching SDK, a
plugin contract test and a CI workflow that runs them.

Pros:

* Drift fails a pull request in the module repo, where it is fixed.
* The check uses the same generator as `gen`, so it can't disagree with it.

Cons:

* Module repos run the SDK in CI.

### Option 3: A Report Across All Modules from Core

A job in threeport/threeport regenerates known modules and reports drift.

Pros:

* One place to see all modules.

Cons:

* Needs access to every module repo, including private ones.
* Finds drift after it is merged, in a repo where it can't be fixed.

## Decision

We chose Option 2:

* `threeport-sdk gen --check` fails when a boilerplate file differs from what
  the SDK generates, when the SDK version doesn't match the pinned Threeport
  version, or when an excluded file carries the boilerplate header. It reports
  scaffolding that differs from what the SDK would scaffold today, and how far
  each excluded file differs from the generated version, without failing.
* The SDK generates `mage install:threeportSdk`, which installs the SDK version
  that `go.mod` pins.
* The SDK generates `cmd/<module>/cmd/install_contract_gen_test.go`, which
  checks that the plugin accepts the install job's arguments.
* The SDK generates a CI workflow that installs the matching SDK, runs
  `gen --check`, and builds and tests the module on every pull request.

Modules pin tagged Threeport releases and regenerate when they move to a new
one.

## Consequences

* A module that hasn't regenerated, or that has edited boilerplate, can't
  merge until it does.
* Moving to a new Threeport release is one change: update `go.mod`, run
  `mage install:threeportSdk` and `threeport-sdk gen`, and commit the result.
* The SDK's version string has to identify the Threeport version it matches,
  including for head builds, so the check can compare them.
* Modules that already have their own CI keep it and add the generated
  workflow, or exclude it and run the same steps.
