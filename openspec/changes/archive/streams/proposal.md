# Proposal

## Why

Network responses and LLM calls were all-or-nothing: bodies were buffered under a cap and output was unobservable until complete, which dominated latency for agent scripts.

## What Changes

Add a pull-based stream value and module, `net.stream`, SSE framing, optional provider streaming and SSE delivery for application results. Streams are one-shot, single-cursor, bounded, owner-thread values that never cross the worker boundary as handles.

## Capabilities

### New Capabilities

- `streams`

Requirements are consolidated in `openspec/specs/`; this archived change records the history and the original design.

### Modified Capabilities

None.

## Impact

Engine stream value and scope, gate wrapping, net capability, LLM adapters, application SSE output, limits and audit.
