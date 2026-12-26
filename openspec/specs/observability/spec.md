# Observability (OpenTelemetry)

## Purpose

Provide Section-level OpenTelemetry distributed tracing, key low-cardinality metrics push, W3C TraceContext propagation across the API and Worker tiers, and optional trace-correlated OTLP log export.

## Requirements

### Requirement: Section-Level Distributed Tracing
The API and Worker tiers SHALL emit OpenTelemetry spans for notebook section execution (`calcside.notebook.exec_section`, `calcside.notebook.run_sections`, and per-section `calcside.section.exec`) and published application invocation (`calcside.application.invoke`), carrying section/run metadata without raw source code, output bodies, or secrets.

#### Scenario: Running notebook sections emits parent and per-section child spans
- **GIVEN** an instance notebook with dependent sections `fetch` and `analyze`
- **WHEN** `RunSections` executes the topological plan
- **THEN** a parent `calcside.notebook.run_sections` span is emitted with child `calcside.section.exec` spans for each executed section carrying `calcside.section.name`, `calcside.section.status`, `calcside.section.steps`, and `calcside.section.duration_ms`

#### Scenario: W3C TraceContext propagates from API to Worker
- **GIVEN** an API request with an active OpenTelemetry span
- **WHEN** the API forwards `RuntimeExec` to `calcside-worker`
- **THEN** `traceparent` is injected into the signed worker HTTP request and the worker creates a child `calcside.worker.exec` span sharing the same trace ID

### Requirement: Key Metrics Push
When `--otel-endpoint` is configured, Calcside SHALL periodically push low-cardinality OTLP/HTTP metrics (`calcside.section.executions`, `calcside.section.duration_ms`, `calcside.section.steps`, `calcside.section.output_bytes`, `calcside.application.invocations`, `calcside.application.duration_ms`, `calcside.http.requests`, and `calcside.http.duration_ms`). High-cardinality identifiers such as `instance_id` or `section` name SHALL NOT be attached as metric labels.

#### Scenario: Section execution records bounded-cardinality metrics
- **GIVEN** an active OpenTelemetry MeterProvider
- **WHEN** a notebook section completes
- **THEN** `calcside.section.executions`, `calcside.section.duration_ms`, `calcside.section.steps`, and `calcside.section.output_bytes` are recorded with only `status` and `via` attributes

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
