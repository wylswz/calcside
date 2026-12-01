# Proposal

## Why

Key creation is a modal with unrelated kinds of authority, so a restricted key's permission editor is below the fold and the MCP connection result is hidden. MCP also special-cases authority: `/mcp` rejects full-access and view-only keys even though those keys already hold broader or safer REST authority, and bound keys are pointed at URLs inconsistently.

## What Changes

- Move key creation to `/keys/new` with explicit access-type cards, the shared instance permission editor as the main content, a persistent review, and a post-creation MCP endpoint and client guide.
- Make MCP a transport rather than a privilege tier: `/mcp` accepts every workspace-scoped key; bound resource keys use `/mcp/instances/{id}` or `/mcp/applications/{id}`.
- Split keys into workspace keys and resource keys. Workspace keys carry an ACL (presets plus advanced overrides) and may create/access instances and applications. Resource keys are bound to one instance or application and carry no workspace ACL.
- Make App development a workspace preset: it does not select an application and can create applications directly.
- Add MCP extension discovery so an agent can find extension sources, operations, config fields and dependencies before configuring a spec.
- Generate the MCP tool surface from the key's authority: view-only keys receive read tools, full-access and restricted keys receive the workspace tools, and application development keys receive the draft tools.
- Keep the existing key API, single-resume and scope rules, and the rule that no API key can publish, roll back or delete an application.

## Capabilities

### New Capabilities

None.

### Modified Capabilities

- `api-keys`: creation page, access-type selection, and the MCP endpoint/tool surface recorded per key.
- `mcp`: workspace routing by scope and an authority-derived tool surface.
- `console`: the new key creation workspace and result state.

## Impact

Console keys page and a new `/keys/new` route, shared instance spec editor in key mode, MCP snippet rendering, API-key access checks, MCP server tool registration and auth, and Cucumber/Playwright coverage.
