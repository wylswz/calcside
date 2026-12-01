# Proposal

## Why

Applications could only run one synchronous call, so SOPs that must wait for an approver, a payment callback or the next business day had no representation.

## What Changes

Model a run as a chain of independent steps. `interrupt.wait` ends a step and carries the handler, expiry handler and context; resuming dispatches a handler on a fresh session. Each interrupt resumes at most once, and no runtime state is kept between steps.

## Capabilities

### New Capabilities

- `applications`

Requirements are consolidated in `openspec/specs/`; this archived change records the history and the original design.

### Modified Capabilities

None.

## Impact

Engine interrupt module, gate, worker protocol, store, run dispatcher, resume API, console inbox and run views. Record/replay of steps remains pending.
