# MCP Specification

## Purpose

Define the Model Context Protocol surface: three stateless streamable-HTTP endpoints, the API-key-only authentication model, and the tool sets exposed for workspace, instance and application scopes. MCP is a transport over the same services as REST, so authorization, validation and audit cannot diverge.

## Requirements

### Requirement: MCP separates authoring (dev) from runtime (invoke) planes

The system SHALL serve MCP over streamable HTTP in stateless mode across two distinct planes: an authoring plane (`/mcp/dev`, `/mcp/dev/instances/{id}`, `/mcp/dev/applications/{id}`) for coding agents, and a runtime plane (`/mcp/apps`, `/mcp/apps/{id}`) for invoking published applications. Legacy aliases (`/mcp`, `/mcp/instances/{id}`, `/mcp/applications/{id}`) MAY remain for compatibility. Deeper subpaths SHALL return not found, and request bodies SHALL be bounded.

#### Scenario: A deeper path is not a route

- **GIVEN** a client connected to `/mcp`
- **WHEN** it requests `/mcp/instances/ins_1/extra`
- **THEN** the response is not found rather than an MCP session

#### Scenario: An oversized body is refused

- **GIVEN** an MCP request body larger than the code limit plus headroom
- **WHEN** the client posts it
- **THEN** the request is rejected without invoking a tool

### Requirement: Runtime MCP exposes published applications as typed tools

`/mcp/apps` SHALL expose each published application the key may invoke as its own MCP tool named from the application and carrying the published release's `input_schema`. `/mcp/apps/{id}` SHALL expose that application's typed invoke tool and a read-only `application_contract` tool. Neither runtime endpoint SHALL expose draft editing, instance, or publishing tools.

#### Scenario: Published apps appear as typed tools

- **GIVEN** a workspace with one published application declaring an `input_schema` and one unpublished draft
- **WHEN** a caller with application invoke permission lists tools on `/mcp/apps`
- **THEN** the published application is listed as a tool with its published `input_schema` and the unpublished draft is absent

#### Scenario: Dev application endpoint rejects invoke-only keys

- **GIVEN** an application-bound invoke-only key
- **WHEN** the caller connects to `/mcp/dev/applications/{id}`
- **THEN** the response is `forbidden` and directs the caller to `/mcp/apps/{id}`

### Requirement: MCP requires an API key and never a cookie

The system SHALL authenticate MCP only with a bearer API key. Session cookies SHALL be rejected with `forbidden`, and a missing key SHALL return `unauthorized`. No MCP endpoint SHALL accept cookie-based authentication, so there is no CSRF or DNS-rebinding surface.

#### Scenario: A console session cannot call MCP

- **GIVEN** a valid console session cookie and no bearer key
- **WHEN** the client calls `/mcp`
- **THEN** the response is `forbidden`

#### Scenario: A missing key is unauthorized

- **GIVEN** an unauthenticated client
- **WHEN** it calls `/mcp`
- **THEN** the response is `unauthorized`

### Requirement: Workspace MCP requires a restricted key

`/mcp` SHALL accept only restricted API keys. Full-access, view-only and cookie-authenticated callers SHALL be rejected with `forbidden`. An instance-bound key SHALL be rejected with a message naming the instance URL. `/mcp/instances/{id}` SHALL accept any key with `run` on that instance and SHALL reject view-only keys. `/mcp/applications/{id}` SHALL accept application-bound keys.

#### Scenario: A full-access key is refused

- **GIVEN** a full-access API key
- **WHEN** it calls `/mcp`
- **THEN** the response is `forbidden` and says a restricted key is required

#### Scenario: A bound key is pointed at its URL

- **GIVEN** an instance-bound key
- **WHEN** it calls `/mcp`
- **THEN** the response explains that the key is bound to an instance and names the instance URL

#### Scenario: A view-only key cannot use the instance endpoint

- **GIVEN** a view-only key
- **WHEN** it calls `/mcp/instances/{id}`
- **THEN** the response is `forbidden`

### Requirement: The tool surface follows the key's spec

The system SHALL build the workspace MCP tool list from the restricted key's instance spec. File tools SHALL be listed only when the spec grants `fs`. The server MUST NOT expose a tool the key's authority cannot use.

#### Scenario: File tools follow the fs grant

- **GIVEN** a restricted key whose spec grants no `fs`
- **WHEN** the client lists tools
- **THEN** `list_files` and `read_file` are absent

### Requirement: Workspace tools act through the sandbox service

The workspace MCP server SHALL expose `create_instance`, `exec`, `notebook`, `read_section`, `run_sections`, `add_section`, `list_files`, `read_file` and `delete_instance`. `exec` SHALL require section metadata because every execution belongs to a notebook section. `create_instance` SHALL return the instance id, expiry and the instance's agent prompt. Every tool SHALL call the sandbox service with the request actor so REST, MCP and audit agree.

#### Scenario: Exec without a section is refused

- **GIVEN** a workspace MCP client
- **WHEN** it calls `exec` with only code and no section
- **THEN** the tool returns an error result and no code runs

#### Scenario: Create returns the agent prompt

- **GIVEN** a restricted key granting `fs`
- **WHEN** it calls `create_instance`
- **THEN** the result contains the instance id, expiry and the instance-specific prompt

### Requirement: Application MCP acts on the real draft

`/mcp/applications/{id}` SHALL expose `application`, `read_section`, `write_section`, `delete_section`, `update_settings`, `test`, `list_test_cases`, `save_test_case`, `delete_test_case`, `run_test_cases` and `check_release`. Tools SHALL operate on the application's actual draft through the application service, and every write SHALL use the draft version for optimistic concurrency. `delete_section` MUST NOT delete `main`.

#### Scenario: A stale write is refused

- **GIVEN** a client that read draft version 7
- **WHEN** it writes a section after another edit advanced the draft to version 8
- **THEN** the write fails with a conflict and the newer draft is unchanged

#### Scenario: Main cannot be deleted

- **GIVEN** an application whose main entry lives in section `main`
- **WHEN** the client calls `delete_section` for `main`
- **THEN** the tool returns an error and the section remains

### Requirement: Publishing is absent from the MCP surface

The application MCP server SHALL NOT expose publish, publish-reviewed, rollback or delete. Those operations SHALL remain unavailable to every API key and SHALL require a console session.

#### Scenario: No publish tool exists

- **GIVEN** an application development key
- **WHEN** the client lists tools
- **THEN** no tool publishes, rolls back or deletes the application

### Requirement: Chart images are optional and degrade safely

When a tool returns displays and the caller requests `images=true`, the system SHALL render each stored, validated spec to PNG and attach it as `ImageContent` after the text block. Without a configured renderer or when rendering fails, the tool SHALL return the text summary and MUST NOT report the call as an error.

#### Scenario: Images are attached when requested

- **GIVEN** an exec that produced one chart and a configured renderer
- **WHEN** the client calls `exec` with `images=true`
- **THEN** the result contains the text line and one PNG image

#### Scenario: Renderer failure is not an exec failure

- **GIVEN** a configured renderer that fails
- **WHEN** the client calls `exec` with `images=true`
- **THEN** the tool returns the text summary and the exec result stays successful
