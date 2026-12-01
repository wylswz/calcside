# Spec Delta

## ADDED Requirements

### Requirement: MCP instructions explain Calcside concepts and application specs

Workspace and application MCP instructions SHALL explain instances, applications, notebook sections, draft/release lifecycle, capabilities, extensions, modules, policies, secrets and limits. They SHALL include the application spec shape and direct agents to call `extensions` before configuring an extension.

#### Scenario: Application spec guidance is available

- **GIVEN** an MCP application-development client
- **WHEN** it reads the instructions
- **THEN** it sees how to fill `spec`, `input_schema` and `output_schema`

### Requirement: Application creation accepts a spec

The workspace `create_application` tool SHALL accept optional `spec`, `input_schema` and `output_schema` JSON in addition to the name. It SHALL preserve raw JSON values and return the application id, draft version and application MCP path.

#### Scenario: Creating an application with a spec

- **GIVEN** a workspace key with application create
- **WHEN** it calls `create_application` with a spec
- **THEN** the application is created with that spec and the result names its MCP path

### Requirement: Workspace MCP supports application development by id

Workspace `/mcp` SHALL expose application outline, section read/write/delete,
settings, test, test-case, release-check and invoke tools keyed by
`application_id` when the key's ACL grants the corresponding application
action. Instance tools SHALL continue to accept only `ins_...` ids.

#### Scenario: An App development key develops without switching endpoints

- **GIVEN** a workspace key with application create/edit ACL
- **WHEN** it creates an application and calls write_application_section
- **THEN** the section is written through the same `/mcp` connection

#### Scenario: An app id is not an instance id

- **GIVEN** an application id
- **WHEN** it is passed to `notebook` or `exec`
- **THEN** the tool returns an instance-not-found error and the instructions point at the application tools
