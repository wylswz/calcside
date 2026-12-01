# Proposal

## Why

An instance was a playground whose results depended on leftover globals, and nothing could be served as a stable typed contract after the instance or its workers were gone.

## What Changes

Add immutable content-addressed releases, persistent instances that point at the live release, ephemeral replicas with fresh sessions per invoke, lease/epoch fencing, durable placement and restart recovery.

## Capabilities

### New Capabilities

- `persistent-instances`

Requirements are consolidated in `openspec/specs/`; this archived change records the history and the original design.

### Modified Capabilities

None.

## Impact

Engine program path, serving contracts, worker protocol, store and migrations, placement, scheduler, API and console.
