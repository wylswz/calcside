# Proposal

## Why

Page order is not dependency order: a consumer could run before its provider, and `depends_on` recorded provenance rather than the current program.

## What Changes

Build the notebook dependency graph from saved code on every read and make it the execution model: edges, diagnostics, state propagation, a deterministic planner, `dry_run`, exec-with-section upstream runs and a live console graph view.

## Capabilities

### New Capabilities

- `notebooks`

Requirements are consolidated in `openspec/specs/`; this archived change records the history and the original design.

### Modified Capabilities

None.

## Impact

`internal/notebook` analysis and planner, sandbox run orchestration, OpenAPI, MCP, prompt and console graph view.
