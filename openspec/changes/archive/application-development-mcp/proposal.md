# Proposal

## Why

MCP reached instance notebooks only. An agent could prototype in a sandbox but could not work on the persistent application that would ship, and API keys capped at Run.

## What Changes

Add `/mcp/applications/{id}` pinned to one application's real draft, with tools to read, edit, test and check release readiness. Add application-bound development keys that raise the ceiling to Configure for that application only; shipping stays human.

## Capabilities

### New Capabilities

- `mcp`
- `api-keys`

Requirements are consolidated in `openspec/specs/`; this archived change records the history and the original design.

### Modified Capabilities

None.

## Impact

MCP package, application service, API keys and access, console application key dialog.
