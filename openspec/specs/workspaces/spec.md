# Workspaces and Access Specification

## Purpose

Define the tenancy and authorization model: workspaces own resources, members hold roles, instances can be shared, and API keys carry a ceiling. Every authorization decision is made in one place and resolves to either `not_found` or `forbidden` without revealing invisible objects.

## Requirements

### Requirement: Every user has a personal workspace

The system SHALL create one personal workspace per user, containing that user's resources. A personal workspace SHALL have exactly one member and MUST NOT gain members; its instances MAY still be shared. Every workspace SHALL always retain at least one owner, and removing or demoting the last owner SHALL be rejected.

#### Scenario: Personal workspace cannot gain members

- **GIVEN** a user's personal workspace
- **WHEN** the user attempts to add another member
- **THEN** the request fails and the membership is unchanged

#### Scenario: The last owner cannot be removed

- **GIVEN** a workspace with one owner
- **WHEN** that owner attempts to leave or be demoted
- **THEN** the change is rejected

### Requirement: Roles map to four actions

The system SHALL model authorization as four actions: `view`, `run`, `configure` and `manage`. `viewer` SHALL have `view`; `editor` SHALL have `view`, `run` and `configure`; `owner` SHALL have all four. Creating, execing, keeping alive and deleting an instance SHALL require `run`; policies, secrets and keys SHALL require `configure`; members, shares and workspace lifecycle SHALL require `manage`.

#### Scenario: A viewer cannot run code

- **GIVEN** a user with the `viewer` role in a workspace
- **WHEN** the user execs code in one of its instances
- **THEN** the request fails with `forbidden` and no code runs

#### Scenario: An editor cannot manage members

- **GIVEN** a user with the `editor` role
- **WHEN** the user tries to add a workspace member
- **THEN** the request fails with `forbidden`

### Requirement: Shares grant per-instance access only

The system SHALL allow an instance to be shared with one user as `viewer` or `editor`. A share SHALL grant `view`, or `view` plus `run`, on that instance only. A share MUST NOT grant access to the workspace's policies, secrets or keys.

#### Scenario: A shared viewer sees the instance but not the workspace

- **GIVEN** an instance shared with a user as `viewer`
- **WHEN** that user lists instances with `shared=true`
- **THEN** the instance appears with its share role and owning workspace name, and the workspace's policies remain inaccessible

#### Scenario: Share changes take effect on the next request

- **GIVEN** a user whose instance share was just revoked
- **WHEN** the user requests the instance
- **THEN** the instance is now reported as `not_found`

### Requirement: Invisible objects are not found, visible ones are forbidden

The system SHALL return `not_found` when the caller lacks `view` on an object, exactly as for a nonexistent id, and SHALL return `forbidden` when the caller has `view` but lacks the requested action. This SHALL apply to instances, executions, audit entries, policies, secrets, keys, applications, runs, interrupts and modules.

#### Scenario: Another user's instance is not found

- **GIVEN** an instance in a workspace the caller cannot view
- **WHEN** the caller requests it by id
- **THEN** the response is `not_found`, identical to an unknown id

#### Scenario: A visible instance with insufficient action is forbidden

- **GIVEN** a caller with `view` but not `run` on an instance
- **WHEN** the caller requests exec
- **THEN** the response is `forbidden`

### Requirement: Authorization is computed per request in one module

The system SHALL decide authorization only in the access module, combining the caller's current role, the API key ceiling and instance shares. Effective actions SHALL be computed on every request and MUST NOT be copied onto sessions or keys, so role changes and membership removal take effect on the next request. Services MUST NOT compare user ids themselves, and every generated operation SHALL have an access-table entry enforced by a route-coverage test.

#### Scenario: Membership removal takes effect immediately

- **GIVEN** a member whose key was issued while they had `editor`
- **WHEN** an owner removes the member and the key makes its next request
- **THEN** the request is denied even though the key still exists

#### Scenario: A new route without an access entry fails CI

- **GIVEN** a generated API operation with no access-table entry
- **WHEN** the route-coverage test runs
- **THEN** the test fails and names the operation

### Requirement: Keys never exceed their creator and never configure

The system SHALL cap a key's actions at the intersection of its creator's current role in the key's workspace and the key's own ceiling. A key SHALL belong to exactly one workspace and MUST NOT follow instance shares. Keys SHALL never hold `configure` or `manage`, so an agent key cannot create, edit or delete policies, secrets, members or keys.

#### Scenario: A full-access key cannot edit policies

- **GIVEN** a full-access API key
- **WHEN** it attempts to update a library policy
- **THEN** the request fails with `forbidden`

#### Scenario: A key's workspace is fixed

- **GIVEN** an API key issued in workspace A
- **WHEN** a request names workspace B
- **THEN** the request fails with `forbidden`

### Requirement: Workspace-scoped routes take an optional workspace parameter

The system SHALL accept an optional `workspace` query parameter on routes that list or create workspace resources, defaulting to the caller's personal workspace. Instance routes SHALL stay id-addressed. The shared-instance listing SHALL be available to console sessions and SHALL reject API keys.

#### Scenario: Omitting workspace uses the personal workspace

- **GIVEN** a caller who belongs to several workspaces
- **WHEN** the caller lists instances without a `workspace` parameter
- **THEN** only the personal workspace's instances are returned

#### Scenario: Keys cannot list shared instances

- **GIVEN** a caller authenticated with an API key
- **WHEN** it requests `shared=true`
- **THEN** the response is `forbidden`

@acceptance
#### Scenario: Inviting an unregistered email returns a non-enumerating pending invitation
- **GIVEN** a shared workspace named "Acceptance Invite Team"
- **WHEN** I invite "nobody-acceptance@example.invalid" as "viewer"
- **THEN** the response status is 202
- **AND** the workspace has a pending invitation for "nobody-acceptance@example.invalid"
