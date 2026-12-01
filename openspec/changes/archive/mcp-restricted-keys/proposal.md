# Proposal

## Why

An API key carried its owner's full authority, so an agent could create any instance, use every vault secret and read every instance. Connecting an agent also required custom code, and the agent prompt grew with the whole standard library.

## What Changes

- Restricted API keys: a key may carry an instance spec and a live-instance cap; it creates only from that spec and acts only on the instances it created.
- `POST /mcp`: a stateless streamable-HTTP MCP server over the sandbox service, authenticated with an API key, exposing instance tools.
- On-demand documentation: `help(name)` for modules, capabilities and extension operations, with one-line summaries in the prompt.
- Console: key creation exposes access type, and the post-creation guide shows the MCP URL and client snippets.

## Capabilities

### New Capabilities

- `api-keys`: restricted, full-access and view-only key authority.
- `mcp`: the MCP transport, authentication and instance tool surface.
- `stdlib`: `help` and module documentation.

### Modified Capabilities

None.

## Impact

Store (`api_keys.spec`, `api_keys.max_instances`, `instances.key_id`), auth principal and service actor, sandbox service authorization, a new API-only MCP package, stdlib metadata, agent prompt goldens, console keys page, and web snippet tests.
