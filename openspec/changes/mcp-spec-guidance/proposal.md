# Proposal

## Why

Agents still do not know the Calcside vocabulary or how to fill an application spec. The current MCP instructions name tools but do not explain instances, applications, capabilities, extensions, modules, policies, secrets or limits, and `create_application` cannot accept a spec directly.

## What Changes

- Expand workspace and application MCP instructions into a concise Calcside concept and workflow guide.
- Document the application spec shape and a minimal example.
- Let `create_application` accept optional `spec`, `input_schema` and `output_schema`.
- Add workspace `/mcp` application tools keyed by `application_id` so an agent can create and develop an application without switching endpoints.
- Point agents at `extensions` before configuring extension aliases.

## Capabilities

### New Capabilities

None.

### Modified Capabilities

- `mcp`: instruction content and the workspace application-creation tool arguments.

## Impact

MCP instruction constants, `create_application`, MCP tests and the MCP spec.
