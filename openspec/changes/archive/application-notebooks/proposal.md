# Proposal

## Why

An application was one file, so it could not reuse the notebook editor, dependency analysis or graph, and entry points had to be section types.

## What Changes

Make an application one dependency graph of ordinary sections. `main` is the public entry function; handlers are named functions. Reuse notebook analysis without instance globals, and keep debug entries Test-only with no run record.

## Capabilities

### New Capabilities

- `applications`

Requirements are consolidated in `openspec/specs/`; this archived change records the history and the original design.

### Modified Capabilities

None.

## Impact

Application store and service, engine entry dispatch, API, MCP, console Develop and Runs views.
