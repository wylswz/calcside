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

### Requirement: MCP exposes interrupt inspection and resume

Workspace and application MCP servers SHALL expose `list_interrupts`, `get_interrupt` and `resume_interrupt`. Every call SHALL go through the run service so access checks and audit match REST.

#### Scenario: An agent resolves a waiting run

- **GIVEN** a draft run waiting on interrupt.wait
- **WHEN** the agent calls list_interrupts, get_interrupt and resume_interrupt
- **THEN** the run resumes under the same authorization as the REST resume route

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
settings, test, release-check and invoke tools keyed by
`application_id` when the key's ACL grants the corresponding application
action. Instance tools SHALL continue to accept only `ins_...` ids.

#### Scenario: An App development key develops without switching endpoints

- **GIVEN** a workspace key with application create/edit ACL
- **WHEN** it creates an application and calls write_section
- **THEN** the section is written through the same `/mcp` connection

#### Scenario: An app id is not an instance id

- **GIVEN** an application id
- **WHEN** it is passed to `notebook` or `exec`
- **THEN** the tool returns an instance-not-found error and the instructions point at the application tools
