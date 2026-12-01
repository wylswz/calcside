# Proposal

## Why

The console was organized like a database admin tool, so a human supervising agents could not review runs, join code to capability calls, or see who acted and why a call was denied.

## What Changes

Reorganize the console around supervision: instances as supervision workspaces, durable execution output, audit joined to its execution, actor attribution, honest denial states, and status that is readable without relying on colour.

## Capabilities

### New Capabilities

- `console`

Requirements are consolidated in `openspec/specs/`; this archived change records the history and the original design.

### Modified Capabilities

None.

## Impact

Web console, execution records, audit presentation and browser coverage.
