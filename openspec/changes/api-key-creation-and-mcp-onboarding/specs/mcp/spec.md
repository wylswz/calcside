# Spec Delta

## REMOVED Requirements

### Requirement: Workspace MCP requires a restricted key

**Reason**: MCP is a transport, not a privilege tier. Every workspace-scoped key already holds REST authority that MCP should expose under the same checks.

**Migration**: Full-access and view-only keys call `/mcp`; bound keys continue to use `/mcp/instances/{id}` or `/mcp/applications/{id}`.

### Requirement: The tool surface follows the key's spec

**Reason**: The tool surface follows the key's authority, including view-only keys, not only the presence of an instance spec.

**Migration**: Clients see the same workspace tools for full-access and restricted keys, and read-only tools for view-only keys.

## ADDED Requirements

### Requirement: Workspace MCP accepts every workspace-scoped key

The system SHALL accept restricted, full-access and view-only API keys at `/mcp`. Instance-bound and application-bound keys SHALL be rejected with a message naming their scoped URL. `/mcp/instances/{id}` SHALL accept any key with `run` on that instance, and `/mcp/applications/{id}` SHALL accept application-bound keys.

#### Scenario: A full-access key uses the workspace endpoint

- **GIVEN** a full-access API key
- **WHEN** it calls `/mcp`
- **THEN** the MCP session starts with the full workspace tool surface

#### Scenario: A bound key is pointed at its URL

- **GIVEN** an application-bound key
- **WHEN** it calls `/mcp`
- **THEN** the response names `/mcp/applications/{id}` as the correct endpoint

### Requirement: MCP tools follow the caller's authority

The system SHALL generate the MCP tool list from the actor's authority. View-only keys SHALL receive only `notebook`, `read_section`, `list_files` and `read_file`. Full-access and restricted keys SHALL receive the workspace tools, with file tools present only when the boundary grants `fs`.

#### Scenario: View-only exposes no mutating tools

- **GIVEN** a view-only key on `/mcp`
- **WHEN** the client lists tools
- **THEN** no `create_instance`, `exec`, `run_sections` or `delete_instance` tool is listed

#### Scenario: File tools follow the fs grant

- **GIVEN** a restricted key whose spec grants no `fs`
- **WHEN** the client lists tools
- **THEN** `list_files` and `read_file` are absent

### Requirement: Application invoke keys can invoke the live release

The system SHALL expose an `invoke` tool on `/mcp/applications/{id}` that calls the application's live release. An invoke-only application key SHALL receive `application` and `invoke`; a development key SHALL also receive the draft tools. No application MCP tool SHALL publish, roll back or delete the application.

#### Scenario: An invoke-only key gets the invoke surface

- **GIVEN** an application-bound invoke-only key
- **WHEN** the client lists tools on `/mcp/applications/{id}`
- **THEN** `application` and `invoke` are listed and no draft-editing tool is present

#### Scenario: Invoke uses the live release

- **GIVEN** a published application and a newer draft
- **WHEN** the invoke tool is called
- **THEN** the live release runs and the draft is unchanged

### Requirement: Workspace MCP exposes ACL-scoped application tools

The workspace MCP server SHALL expose `list_applications` and
`create_application` when the workspace key's ACL grants application view and
create. `create_application` SHALL return the application id, draft version
and `/mcp/applications/{id}` path. The server SHALL expose no application tool
outside the key's ACL.

#### Scenario: A non-app key has no application creation tool

- **GIVEN** a workspace key without application create
- **WHEN** the client lists tools on `/mcp`
- **THEN** `create_application` is absent

### Requirement: MCP exposes extension discovery

Every MCP server with an extension catalog SHALL expose a read-only
`extensions` tool. It SHALL return available sources, versions, descriptions,
dependencies, operations, parameters and config fields, and MUST NOT return
resolved secret values.

#### Scenario: Extension discovery is read-only

- **GIVEN** a key with no workspace configuration rights
- **WHEN** it calls `extensions`
- **THEN** the catalog is returned and no workspace state changes
