# Spec Delta

## Purpose

Defines production observability and safe failure behavior: structured logs without credential leakage, correlated errors, metrics and tracing, bounded HTTP servers, database-aware readiness, and visible audit backpressure.

## ADDED Requirements

### Requirement: Operational logs are structured and credential-safe

API, worker and renderer logs SHALL be structured with severity, time, service, request or correlation identifiers where available. Logs MUST NOT contain session cookies, API keys, vault secret values, authorization headers or raw provider error bodies containing credentials.

#### Scenario: A panic does not leak cookies

- **GIVEN** a request carrying a session cookie that triggers a server panic
- **WHEN** recovery logs are written
- **THEN** the cookie and authorization header values are absent or redacted

#### Scenario: Logs use machine-readable severity

- **GIVEN** production JSON logging is enabled
- **WHEN** an info or warning event is emitted
- **THEN** the entry has structured severity and message fields rather than an unstructured stderr line

### Requirement: Public internal errors are sanitized and correlated

Public 5xx responses SHALL expose a stable generic error and correlation id, not raw database errors, file paths, worker addresses or implementation details. The server log for the same failure SHALL include the underlying error and enough context to diagnose it.

#### Scenario: A database failure is hidden from the client

- **GIVEN** a database error while serving an authenticated request
- **WHEN** the client receives the response
- **THEN** it sees a generic internal error with a request id and no SQL text

#### Scenario: Operators can correlate the failure

- **GIVEN** a sanitized 5xx response
- **WHEN** an operator searches logs by its request id
- **THEN** the underlying error and route context are present

### Requirement: HTTP servers and clients have bounded lifecycles

Public and internal HTTP servers SHALL configure header, read, write and idle timeouts appropriate to long-running execution endpoints. Outbound worker and renderer clients SHALL configure connect, response-header and overall deadlines rather than unbounded blocking.

#### Scenario: A slow header reader cannot hold a connection forever

- **GIVEN** a client that connects but never finishes sending headers
- **WHEN** the header timeout elapses
- **THEN** the server closes the connection without consuming a worker indefinitely

#### Scenario: Worker calls cannot hang without a deadline

- **GIVEN** a worker endpoint that accepts a connection and never responds
- **WHEN** the API calls it
- **THEN** the request fails after its configured deadline and the route is handled as unavailable

### Requirement: Production services expose operational metrics

API, worker and renderer processes SHALL expose metrics for request rates and latency, active executions, queue or semaphore saturation, worker membership, database pool usage, object-store failures, audit queue depth and dropped events. Metrics MUST NOT carry tenant secret values or raw code.

#### Scenario: Audit queue saturation is visible

- **GIVEN** the audit writer falling behind
- **WHEN** metrics are scraped
- **THEN** queue depth and dropped or deferred event counts are visible

#### Scenario: Database pool exhaustion is visible

- **GIVEN** all configured SQL connections in use
- **WHEN** metrics are scraped
- **THEN** open, idle and waiting connection counts are present

### Requirement: Requests carry distributed trace context

The system SHALL propagate standard trace context across API, worker, child execution, renderer and supported external calls. Cloud trace integration SHALL correlate provider load-balancer traces with application spans where configured.

#### Scenario: An invoke spans API and worker

- **GIVEN** tracing enabled on API and worker
- **WHEN** an application invoke completes
- **THEN** the trace contains correlated API and worker spans with the same trace id

### Requirement: Readiness reflects required dependencies

API readiness SHALL fail when required database, object storage or internal control-plane dependencies are unavailable. Worker readiness SHALL continue to require live registration, and renderer readiness SHALL reflect the ability to accept bounded render work.

#### Scenario: Database loss makes API unready

- **GIVEN** a running API whose PostgreSQL connection fails
- **WHEN** `/readyz` is checked
- **THEN** readiness fails while liveness can remain successful

### Requirement: Audit loss is explicit and bounded

Audit buffering SHALL have explicit capacity, drop or backpressure behavior, and durable accounting. When events cannot be written, operators SHALL receive a metric and structured log that identifies the count and affected service without exposing event payloads.

#### Scenario: A full audit queue is not silent

- **GIVEN** an audit queue at capacity
- **WHEN** another audited operation occurs
- **THEN** the system records a dropped-event or backpressure signal visible in logs and metrics
