# Spec Delta

## ADDED Requirements

### Requirement: Application execution slots are tenant-bounded

Application invoke and draft-test concurrency SHALL be bounded per workspace as well as globally. Excess requests SHALL receive an explicit limit response rather than occupying all shared test or worker slots.

#### Scenario: Draft tests do not starve other tenants

- **GIVEN** a workspace using its full concurrent draft-test allocation
- **WHEN** another workspace starts a draft test
- **THEN** the second workspace can still use its own allocation

#### Scenario: Excess invokes are limited

- **GIVEN** a workspace beyond its invoke concurrency allocation
- **WHEN** another invoke arrives
- **THEN** it is rejected or bounded-queued with a rate or quota error

## MODIFIED Requirements

### Requirement: Each interrupt resumes at most once

The system SHALL expose `POST /api/v1/interrupts/{id}/resume` with a raw JSON object body. The request SHALL be accepted with the bound resume token carried in the request body or an authorization header, or by a caller with `run` on the application. Resume tokens MUST NOT be accepted in URL query strings. The first successful resume SHALL win through a store compare-and-swap, and later attempts SHALL return `409 already_resolved`.

#### Scenario: A second resume is rejected

- **GIVEN** an interrupt already resumed
- **WHEN** another caller resumes it
- **THEN** the response is `409` with `already_resolved` and no handler runs

#### Scenario: The bound token works before activation

- **GIVEN** an interrupt reserved during a step
- **WHEN** the resume token is used while the reservation is still pending
- **THEN** the resume is accepted and the handler is dispatched once

#### Scenario: A query-string token is rejected

- **GIVEN** a valid resume token placed in the URL query string
- **WHEN** the resume endpoint is called
- **THEN** the token is not accepted and the URL form is reported as unsupported
