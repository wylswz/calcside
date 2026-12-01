# Proposal

## Why

Application runs can pause on `interrupt.wait`, but MCP only reports the waiting state. An agent cannot inspect or resume the interrupt without falling back to REST.

## What Changes

- Expose `list_interrupts`, `get_interrupt` and `resume_interrupt` on workspace and application MCP servers.
- Route every call through the run service so access checks and audit match REST.

## Capabilities

### New Capabilities

None.

### Modified Capabilities

- `mcp`: interrupt inspection and resume tools.

## Impact

MCP handler wiring, tool registration, instructions and tests.
