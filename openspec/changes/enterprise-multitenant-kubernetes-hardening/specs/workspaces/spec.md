# Spec Delta

## ADDED Requirements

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
