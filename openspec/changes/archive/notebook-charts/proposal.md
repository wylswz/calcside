# Proposal

## Why

Humans read tables slowly and agents cannot see shape, while hand-written SVG was static, never interactive and unreadable to a model.

## What Changes

Add a declarative Vega-Lite subset spec built by pure constructors, validated against an allowlist, redacted before rendering and stored with the execution. Render it interactively in the console and as PNG through a stateless renderer for MCP.

## Capabilities

### New Capabilities

- `charts`

Requirements are consolidated in `openspec/specs/`; this archived change records the history and the original design.

### Modified Capabilities

None.

## Impact

`internal/chart` validator, `chart` module, `contrib/charts`, `io.display`, worker contract, store, OpenAPI, MCP, console and a new render service.
