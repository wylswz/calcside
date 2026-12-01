# Proposal

## Why

Nondeterminism enters only through the gate, yet a failing run cannot be reproduced without credentials or network, evals are not reproducible, and what-if questions about policy, code or a single response are unanswerable.

## What Changes

Record every externally sourced value on a tape with the inputs that determine the rest of the run, and replay it from zero. One infrastructure serves instance execs and application steps, with divergence reporting.

## Capabilities

### New Capabilities

- `record-replay`

### Modified Capabilities

None.

## Impact

Gate interceptor, tape codec and store, replay engine, API and console; follow-ups include lost-instance recovery.
