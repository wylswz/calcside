# Tenant Guardrails Specification

## Purpose

Defines enterprise multi-tenant isolation and fairness controls: global quotas, tenant suspension, rate limiting, bounded concurrent work, network egress budgets, and operator-controlled onboarding that keep one tenant from exhausting shared capacity.

## Requirements

### Requirement: Tenant-owned persistence access is workspace-scoped

Store and service interfaces that access tenant-owned data SHALL require the owning workspace scope. Queries SHALL combine workspace and resource identity rather than fetching tenant data by resource ID alone. Client workspace values SHALL be untrusted hints until authentication establishes the active workspace.

#### Scenario: Cross-workspace lookup is invisible

- **GIVEN** an instance owned by workspace A
- **WHEN** a scoped store read uses workspace B with the same instance ID
- **THEN** the result is not found and no instance data is returned

#### Scenario: Client workspace input is not authoritative

- **GIVEN** an authenticated caller who is not a member of workspace B
- **WHEN** the caller supplies workspace B as a query, header or path parameter
- **THEN** authentication or authorization rejects the workspace selection before any service or store operation uses it

### Requirement: Legacy tenant resolution is narrow

Legacy unqualified resource lookup MAY use a narrow tenant locator. The locator SHALL return at most the owning workspace and resource kind, and MUST NOT return resource payloads, ciphertexts, files, secrets or object bytes.

#### Scenario: Legacy locator does not expose payloads

- **GIVEN** a legacy route that only carries an opaque resource ID
- **WHEN** tenant resolution runs before authorization
- **THEN** the locator returns at most the owning workspace and resource kind, and all subsequent data access is workspace-scoped

### Requirement: User quotas apply across all workspaces

Resource quotas for instances, applications and other execution capacity SHALL apply to the owning user globally across every workspace they can create or use. The number of workspaces a user may create SHALL also be bounded.

#### Scenario: Extra workspaces do not multiply quota

- **GIVEN** a user at the global live-instance quota across several workspaces
- **WHEN** the user creates another workspace and requests another instance
- **THEN** creation is rejected with a quota error

#### Scenario: Workspace creation is capped

- **GIVEN** a user at the workspace creation limit
- **WHEN** the user creates another workspace
- **THEN** the request is rejected with a quota error

### Requirement: Quota admission is atomic

Admission control for instances, applications and other quota-bearing resources SHALL reserve or account for capacity in the same transactional decision that creates the resource. Concurrent requests MUST NOT exceed the configured quota through check-then-create races.

#### Scenario: Concurrent creates stop at the quota

- **GIVEN** a user with one remaining instance slot and two concurrent create requests
- **WHEN** both requests complete
- **THEN** at most one instance is created and the other request receives a quota error

### Requirement: Operators can suspend abusive tenants

The system SHALL provide an operator control plane to suspend and restore users and workspaces. Suspended users SHALL be unable to authenticate or use existing sessions or keys, and suspended workspaces SHALL reject new work while active sandboxes and serving replicas are stopped or fenced.

#### Scenario: A suspended user token stops working

- **GIVEN** a user with a valid session or API key
- **WHEN** an operator suspends the user and the token is used again
- **THEN** the request is rejected as unauthorized or forbidden

#### Scenario: A suspended workspace cannot start work

- **GIVEN** a suspended workspace
- **WHEN** a member creates an instance or invokes an application
- **THEN** the request is rejected and no worker capacity is consumed

### Requirement: Shared execution slots are fairly bounded per tenant

Concurrent execs, application invokes, draft tests, artifact previews and render requests SHALL have per-user or per-workspace concurrency caps in addition to global process caps. Excess requests SHALL be rejected or queued within explicit bounds rather than starving other tenants.

#### Scenario: One tenant cannot consume every slot

- **GIVEN** a worker with available global execution slots
- **WHEN** one workspace exceeds its concurrent execution cap
- **THEN** excess requests receive a limit response while other workspaces can still execute

### Requirement: Network use has product-level egress budgets

The `net` capability SHALL enforce configurable per-exec request count, upload-byte and cumulative response-byte budgets. Operators SHALL be able to configure time-windowed workspace egress budgets appropriate to their enterprise network policy.

#### Scenario: Request count is capped

- **GIVEN** an instance with a per-exec network request budget of two
- **WHEN** the script attempts a third request
- **THEN** the call fails with a network budget error before sending traffic

#### Scenario: Workspace egress budget is enforced

- **GIVEN** a workspace that has exhausted its configured egress-byte budget
- **WHEN** another outbound request is attempted
- **THEN** the request is denied and the denial is auditable

### Requirement: Authentication and API abuse are rate-limited per principal

Login, account provisioning, instance creation, exec, invoke, MCP, policy validation and other expensive endpoints SHALL enforce per-IP plus per-user or per-key rate limits. A login failure budget SHALL be scoped to the account and source rather than one global counter across all users.

#### Scenario: Attack traffic does not lock out every user

- **GIVEN** repeated failed login attempts against one account from one IP
- **WHEN** another user logs in from a different IP with correct credentials
- **THEN** the legitimate login is not denied by the first account's failures

#### Scenario: Excessive exec requests are throttled

- **GIVEN** a caller exceeding the configured exec rate limit
- **WHEN** another exec request arrives
- **THEN** it receives a rate-limit response without starting work

### Requirement: Workspace entity counts are bounded

The system SHALL enforce configurable limits on API keys, secrets, policies, modules, application releases, LLM providers and similar workspace entities. Limit failures SHALL be explicit product errors rather than database or memory exhaustion.

#### Scenario: Too many secrets are rejected

- **GIVEN** a workspace at its secret-count limit
- **WHEN** another secret is created
- **THEN** creation fails with a limit error and no secret is stored

### Requirement: Enterprise account provisioning is operator-controlled

Enterprise deployments SHALL support domain allowlists, invitation or directory-driven provisioning, and operator-controlled capability restrictions for new accounts. Public self-serve signup is not required, but unauthorized provisioning attempts SHALL fail closed.

#### Scenario: An unapproved domain cannot provision a tenant

- **GIVEN** account provisioning restricted to approved enterprise domains
- **WHEN** a user outside those domains attempts first login
- **THEN** no tenant is provisioned and the denial is logged without sensitive data

#### Scenario: Operators can restrict high-risk capabilities for new accounts

- **GIVEN** a deployment policy that withholds outbound network access from new accounts
- **WHEN** a newly provisioned user creates an instance requesting unrestricted `net`
- **THEN** the request is rejected according to that policy
