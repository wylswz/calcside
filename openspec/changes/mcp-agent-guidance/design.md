# Design

## Resource kinds

Workspace instructions state:

- **Instance** — ephemeral capability-gated sandbox, TTL-bound, explored through `/mcp/instances/{id}` or the workspace instance tools.
- **Application** — durable service with a draft and immutable release, edited through `/mcp/applications/{id}`; publishing stays human.

## Extensions

Instructions require calling `extensions` before adding or configuring an extension. The agent must use the returned canonical `source@version`, operation names and parameters, config fields and dependencies; it must not guess an operation or configuration shape.

## Sections

Application instructions describe sections as modules:

- one responsibility per section;
- shared constants/helpers live in named sections;
- names flow through the dependency graph, not page order;
- `main` orchestrates rather than containing the whole program.

## Tests

Assert the instruction strings contain the resource distinction, extension discovery directive and section modularization guidance; run MCP tests.
