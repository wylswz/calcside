# Proposal

## Why

Publishing was one click with no view of what changed. The draft is not the whole candidate: normalization, extension pins and policy snapshots can change behavior without a code edit.

## What Changes

Make every publish a reviewed change from base to candidate: a server-computed preview with digests and a semantic diff, a digest-bound publish that rejects moved inputs, and durable per-resource history with comparison and restore.

## Capabilities

### New Capabilities

- `applications`
- `modules`

Requirements are consolidated in `openspec/specs/`; this archived change records the history and the original design.

### Modified Capabilities

None.

## Impact

Application and module publish services, release history store, API, console review dialog and SDK.
