# Observability Specification

## Purpose

Defines end-to-end observability and safe failure behavior across API, worker, and renderer processes: Section-level OpenTelemetry distributed tracing, low-cardinality OTLP metrics push, optional trace-correlated OTLP log export, structured credential-safe logs, correlated errors, bounded HTTP lifecycles, database-aware readiness, and visible audit backpressure.

## Requirements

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

### Requirement: Section-Level Distributed Tracing

The API and Worker tiers SHALL emit OpenTelemetry spans for notebook section execution (`calcside.notebook.exec_section`, `calcside.notebook.run_sections`, and per-section `calcside.section.exec`) and published application invocation (`calcside.application.invoke`), propagating standard W3C TraceContext across API, worker, child execution, renderer, and supported external calls without carrying raw source code, output bodies, or secrets.

#### Scenario: Running notebook sections emits parent and per-section child spans

- **GIVEN** an instance notebook with dependent sections `fetch` and `analyze`
- **WHEN** `RunSections` executes the topological plan
- **THEN** a parent `calcside.notebook.run_sections` span is emitted with child `calcside.section.exec` spans for each executed section carrying `calcside.section.name`, `calcside.section.status`, `calcside.section.steps`, and `calcside.section.duration_ms`

#### Scenario: W3C TraceContext propagates from API to Worker

- **GIVEN** an API request with an active OpenTelemetry span
- **WHEN** the API forwards `RuntimeExec` or an application invoke to `calcside-worker`
- **THEN** `traceparent` is injected into the signed worker HTTP request and the worker creates a correlated child span sharing the same trace ID

### Requirement: Operational and Key Execution Metrics Push

API, worker, and renderer processes SHALL expose and (when `--otel-endpoint` is configured) periodically push low-cardinality OTLP/HTTP metrics covering section execution, application invocations, HTTP requests, worker membership, database pools, and audit queues. High-cardinality identifiers or tenant secrets MUST NOT appear as metric labels.

#### Scenario: Section execution records bounded-cardinality metrics

- **GIVEN** an active OpenTelemetry MeterProvider
- **WHEN** a notebook section completes
- **THEN** `calcside.section.executions`, `calcside.section.duration_ms`, `calcside.section.steps`, and `calcside.section.output_bytes` are recorded with only `status` and `via` attributes

#### Scenario: Audit queue saturation is visible

- **GIVEN** the audit writer falling behind
- **WHEN** metrics are scraped or pushed
- **THEN** queue depth and dropped or deferred event counts are visible

#### Scenario: Database pool exhaustion is visible

- **GIVEN** all configured SQL connections in use
- **WHEN** metrics are scraped or pushed
- **THEN** open, idle and waiting connection counts are present

### Requirement: Optional OTLP Log Push

OTLP log export SHALL be disabled by default and enabled only when `--otel-logs-enabled` (or `CALCSIDE_OTEL_LOGS_ENABLED=true`) is set alongside `--otel-endpoint`. When enabled, structured `slog` records SHALL be tee'd to both local output and the OTLP log exporter with trace/span correlation preserved.

#### Scenario: Logs are not pushed unless explicitly enabled

- **GIVEN** `--otel-endpoint` is set with `--otel-logs-enabled=false`
- **WHEN** traces, metrics, and structured logs are emitted and flushed on shutdown
- **THEN** `/v1/traces` and `/v1/metrics` receive OTLP payloads and `/v1/logs` receives zero requests

#### Scenario: Logs are pushed with trace correlation when enabled

- **GIVEN** `--otel-endpoint` is set with `--otel-logs-enabled=true`
- **WHEN** a section execution emits trace-correlated `slog.InfoContext` records and flushes on shutdown
- **THEN** `/v1/traces`, `/v1/metrics`, and `/v1/logs` all receive OTLP payloads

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
