# Proposal

## Why

Agent scripts fan out over collections constantly, but the only execution model is a serialized exec loop, so independent I/O-bound work stays sequential.

## What Changes

Add engine-level `map(items, fn, concurrency=8)` and `amap(items, fns, concurrency=8)` that run on bounded worker threads with copy isolation: each task receives a fresh clone of the callable and its captured state, and the parent sees only returned values.

## Capabilities

### New Capabilities

None.

### Modified Capabilities

- `stdlib`

## Impact

Engine globals, capture cloning, preflight, cancellation and resource budgets; no worker-protocol change.
