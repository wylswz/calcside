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
