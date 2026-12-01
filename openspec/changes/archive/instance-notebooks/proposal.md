# Proposal

## Why

Globals survived between execs, but the code that produced them was scattered over execution history, so a lost process could not be rebuilt and an agent could not see what was defined.

## What Changes

Make the notebook explicit: ordered named sections with descriptions and derived facts, an outline first, derived run states, scratch drift, and restoration to an empty process on first use with an explicit notice.

## Capabilities

### New Capabilities

- `notebooks`

Requirements are consolidated in `openspec/specs/`; this archived change records the history and the original design.

### Modified Capabilities

None.

## Impact

Store and migrations, sandbox service, API, MCP tools, agent prompt and console.
