# Spec Delta

## ADDED Requirements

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
