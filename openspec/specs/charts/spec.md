# Charts Specification

## Purpose

Define the declarative chart data model, its validation and limits, console rendering, and the stateless image renderer used by agents. One validated Vega-Lite subset spec is the single source for both the interactive console view and the PNG snapshot.

## Requirements

### Requirement: Charts are declarative specs built by pure constructors

The system SHALL provide the pure `chart` module with `spec`, `field`, `infer_type`, `layer`, `hconcat`, `vconcat`, `validate` and `summary`. The `contrib/charts` extension SHALL provide ready-made chart types built on those constructors. The `io` capability SHALL expose `io.display(spec)`, which validates the spec and appends it to the exec's display buffer through the gate.

#### Scenario: A constructor produces a valid spec

- **GIVEN** a script with `io` granted
- **WHEN** it builds a spec with `chart.spec` and calls `io.display`
- **THEN** the spec is validated, stored with the execution and returned in the exec result

#### Scenario: An invalid spec fails with a path

- **GIVEN** a spec using an unsupported mark
- **WHEN** the script calls `io.display`
- **THEN** the call fails with an error naming the JSON path

### Requirement: Spec validation is an allowlist

The system SHALL validate the spec against an allowlist of top-level keys, inline `data.values` only, permitted marks, encodings, transforms, params and config keys. URLs, external datasets, images, geoshapes, hrefs and user-authored expression strings SHALL be rejected. A rejected spec SHALL fail; it MUST NOT be silently repaired.

#### Scenario: A URL dataset is rejected

- **GIVEN** a spec with `data.url`
- **WHEN** it is validated
- **THEN** validation fails at the `data.url` path

#### Scenario: Expressions are rejected

- **GIVEN** a spec with a `calculate` transform
- **WHEN** it is validated
- **THEN** validation fails and no chart is stored

### Requirement: Chart limits are fixed ceilings

The system SHALL enforce at most 8 displays per exec, 256 KiB per spec, 1 MiB of displays per exec, 5,000 rows across all `values`, tree depth 32, 1 KiB strings and a 2,000 by 2,000 pixel canvas. Exceeding a limit SHALL be a script error, never silent truncation.

#### Scenario: The display count is bounded

- **GIVEN** an exec that already displayed 8 charts
- **WHEN** it displays a ninth
- **THEN** the call fails with a limit error

#### Scenario: Too many rows fail rather than truncate

- **GIVEN** a spec whose combined values exceed 5,000 rows
- **WHEN** it is displayed
- **THEN** the call fails and no partial chart is stored

### Requirement: Displays are redacted before rendering and stored with the execution

The system SHALL redact known secret values from every string in a spec before the spec leaves the instance and before any rendering. Displays SHALL be stored with the execution and served only by the execution detail endpoint; list responses SHALL carry only a count. Displays SHALL never appear in the notebook outline.

#### Scenario: Secret values never reach the renderer

- **GIVEN** a spec whose title contains a known secret
- **WHEN** the execution result is returned
- **THEN** the stored and rendered title is redacted

#### Scenario: List responses omit chart content

- **GIVEN** an execution with two displays
- **WHEN** executions are listed
- **THEN** the row reports a display count and no spec

### Requirement: The console renders specs safely

The system SHALL render stored specs in the console with `vega-embed` using the AST interpreter, a deny-all data loader and no `eval`. The actions menu SHALL be limited to saving a PNG and viewing the spec. The chart's box SHALL be reserved from the spec's width and height before the lazy chunk loads, and charts SHALL be keyed by spec hash so polling does not reset zoom or brush.

#### Scenario: The loader denies external data

- **GIVEN** a stored spec that somehow names a URL
- **WHEN** the console renders it
- **THEN** the loader rejects the request and no external fetch occurs

#### Scenario: Polling keeps the user's zoom

- **GIVEN** a rendered chart the user zoomed
- **WHEN** a poll returns the same execution
- **THEN** the chart keeps its zoom and brush state

### Requirement: The renderer is stateless and bounded

The system SHALL provide a stateless renderer with `POST /render` accepting a spec, scale and maximum side, returning `image/png`, and `GET /healthz`. Rendering SHALL use embedded fonts only, deny all loaders and file access, and enforce a bounded body, a render timeout, a concurrency cap and a pixel cap. Requests SHALL require a shared key.

#### Scenario: Rendering is authenticated

- **GIVEN** the renderer is configured with a shared key
- **WHEN** a request omits the key
- **THEN** the renderer rejects it

#### Scenario: A slow render is recycled

- **GIVEN** a spec whose render exceeds the timeout
- **WHEN** the renderer processes it
- **THEN** the worker is killed and recycled and the request fails without blocking others
