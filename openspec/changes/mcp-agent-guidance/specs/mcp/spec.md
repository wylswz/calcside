# Spec Delta

## ADDED Requirements

### Requirement: MCP instructions distinguish instances and applications

Workspace and application MCP instructions SHALL state that instances are ephemeral sandboxes and applications are durable services with a draft and immutable release. Workspace instructions SHALL point durable application work at the application MCP endpoint.

#### Scenario: Workspace instructions distinguish the resource kinds

- **GIVEN** an MCP client connected to `/mcp`
- **WHEN** it reads the server instructions
- **THEN** instances and applications are described as different resource kinds

#### Scenario: Application instructions identify the durable draft

- **GIVEN** an MCP client connected to `/mcp/applications/{id}`
- **WHEN** it reads the server instructions
- **THEN** it is told this is a durable application draft and not an ephemeral instance

### Requirement: MCP instructions require extension discovery

MCP instructions SHALL direct agents to call `extensions` before adding or configuring an extension and to use the returned source, version, operations, parameters, config fields and dependencies rather than guessing them.

#### Scenario: Extension discovery precedes configuration

- **GIVEN** an agent adding an extension
- **WHEN** it follows the MCP instructions
- **THEN** it calls `extensions` before editing the spec

### Requirement: Application instructions treat sections as modules

Application MCP instructions SHALL describe sections as modules with one responsibility each, shared names through the dependency graph, and `main` as orchestration rather than a monolithic script.

#### Scenario: Section guidance is present

- **GIVEN** an application MCP client
- **WHEN** it reads the instructions
- **THEN** sections are described as modules and page order is not execution order
