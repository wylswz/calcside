# Proposal

## Why

Publishing a notebook application had no readiness check, no fresh-session evidence and no release history, so a draft that worked only because of editor state could go live.

## What Changes

Define the release interaction: check readiness, verify the candidate in a fresh session, review the resolved candidate against live, publish atomically, confirm readiness, then guide one real invoke. Add immutable history, compare, restore into draft and rollback live.

## Capabilities

### New Capabilities

- `applications`

Requirements are consolidated in `openspec/specs/`; this archived change records the history and the original design.

### Modified Capabilities

None.

## Impact

Application notebook, publish service, readiness and verification, release history, console, SDK and MCP.
