# Record and Replay Specification

## Purpose

Record and replay make an execution a pure function of its tape, so failures reproduce without credentials, evals are stable, and what-if changes can be evaluated against the same external world.

## Requirements

### Requirement: External values are recorded on a tape

The system SHALL record every externally sourced value a program observes through the capability gate, together with the code, input, spec and policy snapshot that determine the rest of the run. Recording SHALL be opt-in, SHALL redact known secrets before storage, and SHALL bound tape size and retention. Audit events MUST NOT carry recorded bodies.

#### Scenario: A recorded run captures gate results

- **GIVEN** an instance with recording enabled
- **WHEN** a script performs `net.get`
- **THEN** the tape stores the response as a segment tied to the call and the run manifest

#### Scenario: Secrets are not stored in clear

- **GIVEN** a recorded call whose response contains a known secret
- **WHEN** the tape is persisted
- **THEN** the stored segment is redacted

### Requirement: Replay reproduces a run without external access

The system SHALL replay a tape by re-executing the program from zero and serving recorded operations instead of performing I/O. A successful replay SHALL reproduce outputs, errors, step counts, globals and the virtual filesystem. A missing or mismatched segment SHALL produce a divergence report rather than silent live I/O.

#### Scenario: Replay needs no network

- **GIVEN** a recorded run whose only external call was `net.get`
- **WHEN** the run is replayed with no network access
- **THEN** the replay succeeds and produces the recorded output

#### Scenario: Divergence is reported

- **GIVEN** a tape recorded for one code version
- **WHEN** the code is replayed after an edit that changes the call arguments
- **THEN** the replay reports the diverging call and does not fall through to the network

### Requirement: Instance execs and application steps share one tape model

The system SHALL use the same tape format, codec and replayer for instance execs and application steps. An application tape SHALL have one segment per step, and a replay SHALL be able to target a single step.

#### Scenario: A run replays step by step

- **GIVEN** an application run with main and one handler step
- **WHEN** the run tape is replayed
- **THEN** both steps replay independently with the same context handoff
