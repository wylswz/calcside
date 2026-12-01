# Spec Delta

## ADDED Requirements

### Requirement: map and amap run with copy isolation

The system SHALL provide engine-level `map(items, fn, *, concurrency=8)` and `amap(items, fns, *, concurrency=8)`. Each task SHALL receive a fresh clone of the callable and its captured state taken at call entry, and the parent SHALL see only returned values. Both SHALL return a list in input order.

#### Scenario: Captured state is isolated per task

- **GIVEN** a function that mutates a captured dict
- **WHEN** it runs over two items with `map`
- **THEN** each task sees its own clone and the parent dict is unchanged

#### Scenario: Results keep input order

- **GIVEN** tasks that finish out of order
- **WHEN** `map` returns
- **THEN** results are ordered like the input list

### Requirement: Inputs are validated before dispatch

The system SHALL require exact lists for items and functions, SHALL reject non-callable functions, and SHALL require equal lengths for `amap`. A mismatch SHALL fail before any task runs. `concurrency` SHALL be a positive integer within the operator cap and SHALL affect scheduling only.

#### Scenario: amap length mismatch fails early

- **GIVEN** two items and three functions
- **WHEN** `amap` is called
- **THEN** the call fails before executing any task

### Requirement: Unsupported captures are rejected

The system SHALL reject values that cannot be safely cloned, including stream handles, in a clone graph, and SHALL reject cross-thread or cross-scope capability access from tasks.

#### Scenario: A stream capture is refused

- **GIVEN** a function capturing a stream handle
- **WHEN** it is passed to `map`
- **THEN** the call fails during preflight

### Requirement: Failures and cancellation propagate

The system SHALL propagate the first task failure, cancellation, step-limit and memory-limit conditions to the caller. Capability I/O performed by tasks SHALL remain gated on the owning execution, and the concurrency bound SHALL be enforced.

#### Scenario: A failing task fails the map

- **GIVEN** one task that raises
- **WHEN** `map` completes
- **THEN** the call fails with that task's error and no partial list is returned
