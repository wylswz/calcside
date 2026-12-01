# Proposal

## Why

Scripts lacked deterministic helpers for URLs, CSV, encoding, hashing, dates and numeric work, so agents reimplemented them per task and produced inconsistent, unbounded code.

## What Changes

Add pure utility modules shared by scripts, extensions, prompt and completion metadata: `url`, `csv`, `base64`, `hashlib`, `regex`, `datetime`, then `stats`, `linalg`, `dist`, `series` and `decimal`. Utilities grant no authority and are bounded.

## Capabilities

### New Capabilities

- `stdlib`

Requirements are consolidated in `openspec/specs/`; this archived change records the history and the original design.

### Modified Capabilities

None.

## Impact

`internal/stdlib` registry, engine and extension preludes, completion metadata, agent prompt, numeric bounds and tests.
