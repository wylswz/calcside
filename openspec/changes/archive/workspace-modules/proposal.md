# Proposal

## Why

There was no way to share Starlark code between consumers: instance exec had no `load()`, applications stored one file, and extensions were the wrong shape for team helper libraries.

## What Changes

Add workspace modules: draft plus immutable published versions, attachment through `spec.modules`, `load("@alias/path.star")`, and a one-level cascade of pinned extension dependencies. Module code inherits the consumer's boundary.

## Capabilities

### New Capabilities

- `modules`

Requirements are consolidated in `openspec/specs/`; this archived change records the history and the original design.

### Modified Capabilities

None.

## Impact

Store, spec normalization, engine load resolution, instance and application creation, worker contract, console and tests.
