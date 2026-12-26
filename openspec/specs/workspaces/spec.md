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

### Requirement: Authentication establishes the active workspace

The authentication layer SHALL resolve the caller's active workspace on every request. Client-supplied workspace values are untrusted hints until validated against the session or API key. Services, stores and resource providers SHALL consume the authenticated workspace scope and MUST NOT independently reinterpret client workspace parameters.

#### Scenario: A session cannot activate a non-member workspace

- **GIVEN** a session user who is not a member of workspace B
- **WHEN** the user supplies workspace B as the requested active workspace
- **THEN** the request is rejected before workspace data is accessed

#### Scenario: A key stays in its fixed workspace

- **GIVEN** an API key issued in workspace A
- **WHEN** a request attempts to activate workspace B
- **THEN** authentication rejects the request regardless of the caller's membership in workspace B

### Requirement: Member and share additions do not enumerate users

Workspace member and instance-share workflows SHALL use invitations, opaque identifiers or another non-enumerating flow. Responses MUST NOT reveal whether an unaffiliated email address is registered, nor add that user without consent.

#### Scenario: Unknown and registered emails receive indistinguishable responses

- **GIVEN** one registered email and one unregistered email outside the workspace
- **WHEN** an owner submits each for invitation
- **THEN** both responses use the same externally visible success or neutral form

#### Scenario: An invitee must accept membership

- **GIVEN** a workspace invitation sent to a user
- **WHEN** the invited user has not accepted it
- **THEN** the user is not an active member and cannot access the workspace

### Requirement: Suspended tenants lose effective access immediately

Authorization decisions SHALL incorporate user and workspace suspension on every request. Suspension SHALL revoke effective access for sessions, API keys, shares and memberships without requiring manual token deletion.

#### Scenario: A suspended member's key is denied

- **GIVEN** a workspace member whose user is suspended
- **WHEN** their existing API key makes its next request
- **THEN** authorization denies the request even though the key row still exists

#### Scenario: A suspended workspace cannot be viewed or run

- **GIVEN** a workspace suspended by an operator
- **WHEN** a member lists or runs its resources
- **THEN** the requests are denied and no execution starts

### Requirement: Pluggable Fine-Grained Authorization Engine (Local ReBAC and SpiceDB)

Authorization decisions for `Subject × Permission × Resource` SHALL route through a pluggable `authz.Engine` abstraction supporting both an embedded store-backed ReBAC engine (`--authz-engine=local`) and SpiceDB HTTP API v1 (`--authz-engine=spicedb`). Backends MUST fail closed on error, and effective permissions MUST always be intersected with API key ceilings and bound scopes.

#### Scenario: Resource-level grant confers least-privilege without workspace escalation

- **GIVEN** a workspace viewer who cannot invoke or configure applications
- **WHEN** a workspace owner grants `app_invoker` on `app_1` only
- **THEN** the user can invoke `app_1`, remains forbidden from configuring `app_1`, and cannot invoke `app_2`

#### Scenario: SpiceDB backend fails closed when unreachable

- **GIVEN** `--authz-engine=spicedb` is configured and the SpiceDB endpoint returns 503
- **WHEN** a permission check is evaluated
- **THEN** the engine returns `false` with an error rather than falling back to allow

### Requirement: Capability-Driven Console UI Authorization Contract

The API SHALL expose `POST /api/v1/authz/check` for batched `Subject × Permission × Resource` evaluation backed by the same `access.Checker` and `authz.Engine` used by API routes. Console UI guards (`useCan` / `<Can>`) SHALL fail closed while loading or on error and SHALL NOT rely on client-only role trust to prevent privilege escalation.

#### Scenario: Batch capability check reflects fine-grained grants and key ceilings

- **GIVEN** a user with `app_invoker` on `app_1`
- **WHEN** the Console calls `POST /api/v1/authz/check` for `invoke` and `configure` on `app_1`
- **THEN** `invoke` returns `allowed: true` and `configure` returns `allowed: false`

### Requirement: Delegable Permission Administration and Self-Inspection

Managing user permissions (`workspace:manage_grants`) SHALL itself be a delegable fine-grained permission (held by workspace owners and delegated `iam_admin` subjects) rather than hardcoded to owners. Every workspace member SHALL be able to inspect their own effective permissions across all 11 domains (`GET /api/v1/workspaces/:id/authz/me`), while inspecting or modifying another member's permissions SHALL require `workspace:manage_grants`.

#### Scenario: Delegated IAM admin manages permissions without gaining compute quota control

- **GIVEN** a workspace viewer granted `iam_admin` on the workspace
- **WHEN** the user grants `app_developer` on an application to another member and checks `manage_compute_quota`
- **THEN** the grant succeeds while `manage_compute_quota` remains denied

#### Scenario: Any workspace member can inspect their own permissions

- **GIVEN** a workspace viewer
- **WHEN** the viewer calls `GET /api/v1/workspaces/:id/authz/me` and attempts `GET /api/v1/workspaces/:id/authz/users/:otherId`
- **THEN** the self-inspection returns their full 11-domain effective permission matrix while inspecting another member is denied with forbidden

### Requirement: Private-by-Default Resource Ownership and Explicit Sharing

Newly created resources (such as applications and instances) SHALL default to `private` visibility — accessible only to their creator, workspace owners, and explicitly shared users. Creators or `workspace:manage_grants` administrators SHALL be able to share a resource with specific users at a fine-grained relation or open visibility to `workspace` or `public`.

#### Scenario: Private resource is hidden from peers until shared or opened

- **GIVEN** a newly created application owned by `creator` in a shared workspace
- **WHEN** a peer workspace editor checks access before sharing, after an `app_invoker` share, and after visibility is opened to `workspace`
- **THEN** access is denied while private, limited to invoke while shared as `app_invoker`, and open to workspace editors once visibility is set to `workspace`
