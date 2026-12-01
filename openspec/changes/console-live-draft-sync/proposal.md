# Proposal

## Why

MCP or another console tab can advance an application draft while this editor is open, but the editor keeps its local copy and continues showing the old version.

## What Changes

- Adopt a newer server draft automatically when the local editor is clean.
- Keep local edits when dirty and surface the existing Saved elsewhere reload prompt.

## Capabilities

### New Capabilities

None.

### Modified Capabilities

- `console`: live draft synchronization with external writers.

## Impact

ApplicationDetail draft state and the existing reload confirmation.
