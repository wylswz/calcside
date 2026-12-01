# Proposal

## Why

Agents confuse ephemeral instances with durable applications, do not know the extension mechanism, and treat an application notebook as one flat script instead of using sections as modules. The MCP instructions and tool descriptions do not state these distinctions.

## What Changes

- Make workspace and application MCP instructions explicitly distinguish instances from applications.
- Require extension discovery through the `extensions` tool before configuring extensions, and explain sources, versions, operations, config fields and dependencies.
- Explain application sections as modules: one responsibility per section, shared names through the dependency graph, `main` orchestrates.
- Update the relevant tool descriptions.

## Capabilities

### New Capabilities

None.

### Modified Capabilities

- `mcp`: agent guidance must distinguish resource kinds, require extension discovery, and explain section modularization.

## Impact

MCP instruction constants, workspace/application tool descriptions, MCP tests, and the MCP spec.
