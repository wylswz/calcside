# Proposal

## Why

Every resource belonged to one user and each service repeated its own ownership check. That supported one person and their agents but not teams, hand-offs or narrower keys, and a new route could silently skip authorization.

## What Changes

Introduce workspaces, members with owner/editor/viewer roles, per-instance shares, and one access module that decides every request from role, key ceiling and share. Add key ceilings, migration to personal workspaces and a route-coverage test.

## Capabilities

### New Capabilities

- `workspaces`

Requirements are consolidated in `openspec/specs/`; this archived change records the history and the original design.

### Modified Capabilities

None.

## Impact

API authorization, store schema and migration, API keys, runtime actor/owner split, audit attribution, console workspace switcher and share dialogs.
