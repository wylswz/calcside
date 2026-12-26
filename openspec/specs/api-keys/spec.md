# API Keys Specification

## Purpose

Define the kinds of API keys, the authority each carries, how keys are created and bound to resources, and how their use is tracked. A key is the human's pre-decided limit on an agent: it never configures the workspace and never exceeds its creator.

## Requirements

### Requirement: Keys have explicit access types

The system SHALL support these key access types: full access (no instance spec), restricted (a fixed instance spec plus a maximum live-instance count), view only (read-only), application-bound (invoke-only or development), and instance-bound. Every key SHALL belong to one workspace. Creating a key SHALL return its secret exactly once and SHALL never return it again.

#### Scenario: The secret is shown once

- **GIVEN** a newly created key
- **WHEN** the caller lists or reads the key later
- **THEN** no secret value is returned and only metadata is shown

#### Scenario: A restricted key requires a valid spec

- **GIVEN** a key creation request with an instance spec that references an unknown policy
- **WHEN** the key is created
- **THEN** creation fails with the same validation error instance creation would produce

### Requirement: Restricted keys create and use only their own instances

A restricted key SHALL create instances only from its stored spec, accepting only labels and a TTL not greater than the spec's, and SHALL act only on instances it created. Listing SHALL be filtered to those instances, and exceeding `max_instances` SHALL fail. A restricted key MUST NOT contain inline secret values.

#### Scenario: A restricted key cannot supply a wider spec

- **GIVEN** a restricted key whose spec grants no network
- **WHEN** the key posts an instance spec that adds `net`
- **THEN** creation fails with `forbidden` and the stored key spec is unchanged

#### Scenario: Another key's instance is not found

- **GIVEN** an instance created by a different key
- **WHEN** a restricted key requests it
- **THEN** the response is `not_found`

#### Scenario: The instance cap is enforced

- **GIVEN** a restricted key at its `max_instances` limit
- **WHEN** it tries to create another instance
- **THEN** creation fails with a limit error

### Requirement: View-only keys cannot run code

A view-only key SHALL read instances, notebooks, runs and files, and SHALL NOT create instances, exec code, keepalive, delete or use the instance MCP endpoint.

#### Scenario: View-only exec is refused

- **GIVEN** a view-only key
- **WHEN** it posts code to exec
- **THEN** the request fails with `forbidden`

#### Scenario: View-only reading is allowed

- **GIVEN** a view-only key for a visible instance
- **WHEN** it reads the notebook and lists files
- **THEN** both requests succeed

### Requirement: Application-bound keys are invoke-only or development

The system SHALL bind a key to one application through `application_id`. An invoke-only key SHALL view and invoke the application's live release. A development key SHALL additionally read and edit the real draft, run the draft and manage test cases, and SHALL be creatable only by an editor of that application. Development SHALL NOT be combined with `view_only`, an instance spec or `instance_id`.

#### Scenario: A development key edits the draft

- **GIVEN** an application-bound development key
- **WHEN** it writes a section through MCP
- **THEN** the draft is updated and its version advances

#### Scenario: Development cannot be requested with a spec

- **GIVEN** a key creation request combining `develop` and `spec`
- **WHEN** the key is created
- **THEN** creation fails with `bad_request`

### Requirement: Shipping actions are never available to API keys

The system SHALL refuse publish, publish-reviewed, rollback and delete of an application to every API key, including development keys. These actions SHALL require a console session with the appropriate role.

#### Scenario: A development key cannot publish

- **GIVEN** an application-bound development key
- **WHEN** it calls the publish endpoint
- **THEN** the request fails with `forbidden` and the live release is unchanged

### Requirement: Bound keys are scoped and revoked with their resource

The system SHALL store one prefixed bound resource id per key (`ins_…` for an instance, `app_…` for an application). A bound key SHALL see only that resource, and SHALL be revoked when the resource is deleted. The API SHALL expose `instance_id` and `application_id` fields mapped from the prefix.

#### Scenario: Deleting the resource revokes the key

- **GIVEN** an application-bound key
- **WHEN** the application is deleted
- **THEN** the key is revoked and further requests fail with `unauthorized`

#### Scenario: A bound key sees only its resource

- **GIVEN** an instance-bound key
- **WHEN** it lists instances
- **THEN** only its bound instance is returned

### Requirement: Key usage is recorded without per-request writes

The system SHALL track `last_used_at` in memory and flush it in batches at most once per minute and on shutdown, never with a synchronous row write per request. The stored update SHALL be monotonic so stale flushes from other replicas are no-ops.

#### Scenario: Concurrent requests do not write per call

- **GIVEN** a key used by many concurrent requests
- **WHEN** the requests complete within one flush interval
- **THEN** at most one batched write updates `last_used_at`

#### Scenario: An older flush does not move time backwards

- **GIVEN** a newer `last_used_at` already stored
- **WHEN** a replica flushes an older timestamp
- **THEN** the stored value is unchanged

@acceptance
#### Scenario: A restricted key creates an instance from its spec
- **WHEN** I create a restricted key with no capabilities
- **THEN** the key secret is returned once
- **WHEN** the restricted key creates an instance
- **THEN** the restricted key instance is created

@acceptance
#### Scenario: A restricted key cannot widen its spec
- **WHEN** I create a restricted key with no capabilities
- **AND** the restricted key submits its own spec
- **THEN** the response status is 403
- **AND** the error code is "forbidden"

@acceptance
#### Scenario: A view-only key cannot execute
- **GIVEN** a running instance with no capabilities
- **WHEN** I create a view-only key
- **AND** the view-only key executes "print(1)"
- **THEN** the response status is 403
- **AND** the error code is "forbidden"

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

### Requirement: Key creation is count-bounded

The number of live API keys per user and per workspace SHALL be bounded by operator-configured limits. Step-bound or internal keys created by the system SHALL be lifecycle-owned and pruned with their owning run rather than accumulating without bound.

#### Scenario: A workspace key cap is enforced

- **GIVEN** a workspace at its live API-key limit
- **WHEN** a member creates another key
- **THEN** creation fails with a limit error and no key is issued

#### Scenario: Internal run keys do not outlive retention

- **GIVEN** a run that created step-bound internal keys
- **WHEN** the run and its retention period complete
- **THEN** those keys are revoked or deleted automatically

### Requirement: High-volume key use is rate-limited without weakening authority

API-key authentication and key-driven exec or invoke traffic SHALL be subject to per-key and per-creator rate limits. A rate-limit denial SHALL not reveal whether a guessed key exists beyond the normal authentication response.

#### Scenario: A hot key is throttled

- **GIVEN** a valid key exceeding its configured request rate
- **WHEN** it makes another execution request
- **THEN** the request receives a rate-limit response and no execution starts

#### Scenario: Invalid keys do not enumerate through limits

- **GIVEN** requests with a nonexistent key
- **WHEN** rate limiting and authentication are applied
- **THEN** the externally visible response does not confirm that the key exists or does not exist beyond the standard unauthorized error
