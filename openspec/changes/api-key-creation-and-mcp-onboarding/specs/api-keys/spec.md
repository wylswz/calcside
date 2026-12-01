# Spec Delta

## ADDED Requirements

### Requirement: Key creation is a dedicated page

The system SHALL create keys at `/keys/new`, reached from the API keys list, with access-type cards chosen before scope fields. Selecting an access type SHALL change only the scope section and the review, not the page geometry. Application-scoped creation SHALL be deep-linkable with the application preselected.

#### Scenario: Choosing an access type keeps the page stable

- **GIVEN** the key creation page
- **WHEN** the user switches from Restricted to Full access
- **THEN** only the scope section and review change and the page does not resize

#### Scenario: Application creation is deep-linkable

- **GIVEN** an application page
- **WHEN** the user chooses Create API key
- **THEN** `/keys/new` opens with that application preselected and development mode offered

### Requirement: Restricted keys use the full permission editor

The system SHALL embed the shared instance permission editor for restricted keys as the page's main content, not an advanced panel. The editor SHALL preserve policy null-versus-empty semantics and typed extension configuration, and advanced JSON SHALL be an alternate mode that does not drop fields. The review SHALL list grants, hosts, extensions, secret names, policies, limits and the instance cap without secret values.

#### Scenario: The editor is not clipped

- **GIVEN** a restricted key with several extensions
- **WHEN** the user configures the boundary
- **THEN** the full editor is visible in the page body with no unmarked scroll region hiding required fields

#### Scenario: The review omits secret values

- **GIVEN** a restricted key referencing a vault secret
- **WHEN** the review is shown
- **THEN** only the reference name appears

### Requirement: Every key result includes its MCP connection

After creation, the system SHALL show the one-time secret, the MCP endpoint selected by scope, and a client guide for that scope. The result SHALL NOT be re-enterable from the key list, and refreshing or leaving SHALL NOT imply the secret can be recovered.

#### Scenario: A workspace key gets the workspace endpoint

- **GIVEN** a newly created restricted key
- **WHEN** the result is shown
- **THEN** it presents `/mcp` and client snippets using the real key

#### Scenario: An application key gets its scoped endpoint

- **GIVEN** a newly created application development key
- **WHEN** the result is shown
- **THEN** it presents `/mcp/applications/{id}` and the draft tool surface

### Requirement: The key list states access and scope

The system SHALL show each key's access type and, for restricted keys, its allowed summary and instance cap. It SHALL NOT offer recovery of a secret that was already shown.

#### Scenario: A restricted row summarizes its boundary

- **GIVEN** a restricted key
- **WHEN** the keys list renders
- **THEN** the row shows its access type and a boundary summary

### Requirement: Workspace keys carry an ACL and resource keys are bound

The system SHALL distinguish workspace keys from resource keys. A workspace
key SHALL have no bound resource and SHALL carry an ACL over instance and
application actions. A resource key SHALL be bound to one instance or
application, SHALL carry no workspace ACL, and SHALL reach only that resource.
`/keys/new` SHALL create workspace keys; resource detail pages SHALL create
resource keys.

#### Scenario: A workspace App development key creates an application

- **GIVEN** a workspace key with the App development ACL
- **WHEN** it creates an application
- **THEN** creation succeeds without selecting an existing application

#### Scenario: A resource key cannot create another application

- **GIVEN** an application-bound key
- **WHEN** it tries to create an application
- **THEN** the request is forbidden

### Requirement: Workspace ACL presets and advanced overrides

The system SHALL support presets for Restricted instance, Full workspace,
View only and App development, plus advanced per-action overrides. Instance
actions SHALL be view, run, create and delete. Application actions SHALL be
view, invoke, create and edit. Instance create SHALL require a valid instance
spec and `max_instances`. No ACL SHALL grant publish, rollback, application
delete, secret, policy or key management.

#### Scenario: Advanced overrides narrow a preset

- **GIVEN** the Full workspace preset
- **WHEN** the user disables application edit and instance delete
- **THEN** the key cannot edit application drafts or delete instances

#### Scenario: App development can edit drafts but not publish

- **GIVEN** a workspace App development key
- **WHEN** it edits a draft and then requests publish
- **THEN** the edit succeeds and publish is forbidden

### Requirement: Workspace MCP exposes application and extension discovery

A workspace MCP server SHALL expose the application discovery and creation
tools allowed by its ACL, and SHALL expose a read-only extension discovery
tool when a catalog is configured. Extension discovery SHALL include sources,
versions, descriptions, dependencies, operations, parameters and config
fields, and MUST NOT resolve secret values.

#### Scenario: An App development key creates an app over MCP

- **GIVEN** a workspace App development key on `/mcp`
- **WHEN** it calls `create_application`
- **THEN** the result contains the application id and its application MCP path

#### Scenario: Extension discovery lists operations

- **GIVEN** a configured extension catalog
- **WHEN** an MCP client calls `extensions`
- **THEN** the result lists extension operations and config fields without secret values
