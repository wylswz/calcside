# Applications Specification

## Purpose

Define notebook applications: a dependency graph of sections with one public `main(input)` entry, immutable releases served to callers, durable runs with interrupts, and versioned test suites with capability mocks. Applications are workspace-scoped and notebook-only.

## Requirements

### Requirement: Applications are notebook-only

The system SHALL create applications from notebook sections. `sections` SHALL be required on create and update, SHALL contain 1 to 64 entries, and SHALL include exactly one entry named `main`. There SHALL be no script mode, entrypoint field or top-level `code` field. Omitting sections on create SHALL scaffold a single `main` section.

#### Scenario: A section list without main is refused

- **GIVEN** an application create request whose sections lack `main`
- **WHEN** the request is made
- **THEN** creation fails with `bad_request` and no application is created

#### Scenario: Omitted sections scaffold main

- **GIVEN** a create request that omits sections
- **WHEN** the application is created
- **THEN** it contains one `main` section and no other section

### Requirement: The public entry is a function, not a section type

The system SHALL publish only a top-level function `main(input)` that takes exactly one positional argument and returns the output. Interrupt handlers SHALL be top-level one-argument functions named by `handler` or `on_expire`; `main` and `_`-prefixed names SHALL NOT be handlers. A section MAY contain several entry functions and helpers.

#### Scenario: A handler name must resolve uniquely

- **GIVEN** two sections defining `on_decision`
- **WHEN** `interrupt.wait` names `on_decision`
- **THEN** the wait fails before committing the interrupt

#### Scenario: A non-callable target is refused

- **GIVEN** `wait(handler="not_a_function")` where the name binds a string
- **WHEN** the program reaches the wait
- **THEN** the step fails and no interrupt is created

### Requirement: Debug entries run through Test only

The system SHALL accept an optional `entry` on the Test endpoint. A non-`main` entry SHALL run as a debug call with the input passed verbatim as bounded JSON, without input-schema validation, output-schema validation or a run record. `interrupt.*` operations SHALL report that interrupts are available only in application runs. Public invoke SHALL always run `main`.

#### Scenario: Debug entry skips the run record

- **GIVEN** an application with a top-level function `summarize`
- **WHEN** Test is called with `entry=summarize`
- **THEN** the function runs and no run is recorded

#### Scenario: Interrupts are unavailable in debug

- **GIVEN** a debug run
- **WHEN** the code calls `interrupt.new`
- **THEN** the call reports that interrupts are runs-only

### Requirement: Interrupts pause a run without keeping runtime alive

The system SHALL provide one interrupt kind created by `interrupt.new(expires_in_s=None)`, returning an id, resume URL and resume token. `interrupt.wait` SHALL end the current step and carry the handler name, optional expiry handler and context. A run SHALL be a chain of independent steps, at most 64, each on a fresh session; no program state SHALL be resumed or kept on a worker.

#### Scenario: A wait ends the step

- **GIVEN** a run whose `main` calls `interrupt.wait`
- **WHEN** the step completes
- **THEN** the run is `waiting` and its output is not yet final

#### Scenario: Step budget is enforced

- **GIVEN** a run that has completed 64 steps
- **WHEN** another interrupt would create a 65th step
- **THEN** the run fails with a step-limit error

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

### Requirement: Interrupt state is sealed and unavailable without a secret key

The system SHALL seal run contexts, events and outputs with the vault cipher. Without a configured `--secret-key`, the system SHALL mint no interrupt slots and SHALL report that interrupts are unavailable.

#### Scenario: No secret key means no interrupts

- **GIVEN** a server started without `--secret-key`
- **WHEN** a program calls `interrupt.new`
- **THEN** the call fails and no interrupt record is created

### Requirement: Publishing is reviewed, digest-bound and atomic

The system SHALL compute a release candidate preview with a digest, a semantic change summary and readiness findings. Publishing SHALL require the reviewed base and candidate digests and SHALL return `409` if either moved. The immutable release SHALL be written first and the live pointer moved after, atomically. Publishing SHALL NOT rebuild different bits than were reviewed.

#### Scenario: A stale review cannot publish

- **GIVEN** a review of candidate digest A
- **WHEN** the draft changes and publish is submitted with digest A
- **THEN** the request returns `409` and the live release is unchanged

#### Scenario: Live pointer moves only after the release exists

- **GIVEN** a valid reviewed candidate
- **WHEN** publish succeeds
- **THEN** a new immutable release exists and the live pointer names it

### Requirement: Releases are immutable and support compare, restore and rollback

The system SHALL keep every published release with its publisher, time, note, digest, sections, spec, schemas and test snapshot. Releases SHALL be comparable, and restoring a release SHALL copy its code, spec, schemas and test cases into the draft. Rollback SHALL create a new release that points at the chosen immutable release and SHALL NOT rewrite history.

#### Scenario: Restore brings back code and tests

- **GIVEN** release v1 with its test suite, and a draft changed since
- **WHEN** v1 is restored into the draft
- **THEN** both v1's code and v1's test cases are in the draft

#### Scenario: Rollback adds history

- **GIVEN** live release v4 and a known-good v2
- **WHEN** an owner rolls back to v2
- **THEN** a new release v5 serves v2's content and v4 remains inspectable

### Requirement: Test cases execute the draft with assertions

The system SHALL store application test cases as Starlark test scripts (`name`, optional `description`, `code`). Running a test case SHALL prepare the current draft at the supplied draft version in test-only mode (without requiring real workspace secrets) and execute the test script with notebook globals, `test.monkey_patch`, and `assert` in scope, reporting status, duration, steps, stdout, and any `assertion_failed` or runtime error. Case code SHALL remain bounded.

#### Scenario: A passing case mocks a capability and asserts the result

- **GIVEN** a saved test case that uses `test.monkey_patch` to stub a capability or `ext` function, calls `main`, and checks the result with `assert.eq`
- **WHEN** the suite runs against the current draft version
- **THEN** the case passes without invoking the real capability side effect and the suite run reports success

#### Scenario: A failing assertion fails the case

- **GIVEN** a saved test case whose `assert.*` check fails
- **WHEN** the suite runs against the current draft version
- **THEN** the case fails with `assertion_failed` and the suite run reports failure

#### Scenario: A stale draft version is refused

- **GIVEN** a suite run requested with an older draft version
- **WHEN** the draft has advanced
- **THEN** the request fails with a conflict and nothing runs

### Requirement: Test runs are recorded against the candidate

The system SHALL record a suite run for the candidate release it tested, so a new draft candidate does not reuse an older run's result. Release detail SHALL expose the latest suite run for its candidate. Test cases SHALL remain a mutable list on the draft and SHALL NOT be snapshotted into published releases in this version.

#### Scenario: A new candidate has no inherited run

- **GIVEN** a passed suite run for candidate A
- **WHEN** the draft changes and produces candidate B
- **THEN** candidate B has no passed run until the suite runs again

#### Scenario: Publishing does not copy tests into the release

- **GIVEN** a draft with saved test cases
- **WHEN** the application is published
- **THEN** the release carries the code and spec, and the test cases stay on the draft

### Requirement: Invoke serves only the live release with a fresh session

The system SHALL serve `POST /api/v1/applications/{id}/invoke` from the application's live release. Every invoke SHALL initialize a fresh session with fresh globals and a `/work` seeded only from release assets, validate input against the input schema, and validate output against the output schema. The draft SHALL never be served.

#### Scenario: Draft edits do not affect invoke

- **GIVEN** a live application whose draft was edited
- **WHEN** a caller invokes the application
- **THEN** the live release's code runs, not the draft

#### Scenario: Input schema violations are rejected

- **GIVEN** a published input schema requiring `name`
- **WHEN** a caller invokes with `{}`
- **THEN** the request fails with `invalid_input` and the program does not run

### Requirement: Applications support mixed workspace and caller-supplied credentials

Each extension in an application spec SHALL support `credential_mode`: `workspace` (default), `caller`, or `workspace_or_caller`. Extensions marked `caller` SHALL embed no workspace secrets and SHALL require ephemeral credentials via `X-Calcside-Credentials` on invoke; `workspace` extensions SHALL reject caller overrides. Caller credentials SHALL be domain-checked, redacted, wiped on return, and never persisted.

#### Scenario: Mixed workspace LLM and caller GitHub credentials

- **GIVEN** a published application where `ext.llm` uses `workspace` credentials and `ext.github` uses `caller` credentials
- **WHEN** a caller invokes the application without `X-Calcside-Credentials`
- **THEN** the request fails before worker dispatch with `missing_caller_credentials` naming `github.token`
- **WHEN** the caller supplies `github.token` in `X-Calcside-Credentials`
- **THEN** the invocation succeeds with workspace LLM credentials and the caller's ephemeral GitHub token, and the token is wiped on return and absent from runs and audit

### Requirement: A returned stream is delivered as server-sent events

When `main` returns a stream, the system SHALL deliver validated items over SSE with per-item redaction and backpressure. Ordinary JSON returns SHALL remain unchanged, and live stream handles SHALL never cross the worker or API boundary.

#### Scenario: Stream results arrive incrementally

- **GIVEN** an application whose `main` returns a stream of three items
- **WHEN** a caller invokes it with SSE accepted
- **THEN** three validated items are delivered in order and the response ends

@acceptance
#### Scenario: A notebook application runs main in a fresh test session
- **GIVEN** a notebook application with a main entry
- **WHEN** I test the draft with input '{"name":"world"}'
- **THEN** the test succeeds
- **AND** the test output is '{"greeting":"hello, world"}'

@acceptance
#### Scenario: A debug entry runs without recording a run
- **GIVEN** a notebook application with a debug entry
- **WHEN** I run debug entry "double" with input 21
- **THEN** the test succeeds
- **AND** the test output is the number 42
- **WHEN** I list the application runs
- **THEN** there are no recorded runs

@acceptance
#### Scenario: Invoke before publish is not ready
- **GIVEN** a notebook application with a main entry
- **WHEN** I invoke the application before publishing
- **THEN** the response status is 503

### Requirement: Release evidence is immutable and reviewable

Every release SHALL retain its candidate digest, semantic changes, section diff and test-suite snapshot so review and history never rebuild different evidence.

#### Scenario: History shows the reviewed evidence

- **GIVEN** a published release
- **WHEN** its history entry is opened
- **THEN** the reviewed digest, diff and test snapshot are available

### Requirement: Capability mocks intercept at the gate

The system SHALL intercept every capability operation at `Gate.Invoke` when a test case supplies mocks. A mock rule SHALL name a target, an optional argument match, and exactly one outcome: a JSON response, a finite stream of items, or an error. Rules SHALL be evaluated in order with an optional match budget, and before-hooks SHALL run first so a test cannot pass where production policy would deny the call.

#### Scenario: A mocked response replaces the real call

- **GIVEN** a rule targeting `ext.tavily.search` with a response
- **WHEN** the test calls that operation
- **THEN** the script receives the response and no real request is made

#### Scenario: Policy still denies before the mock

- **GIVEN** a policy that denies the target host and a matching mock rule
- **WHEN** the test runs
- **THEN** the call fails with `policy_denied`

### Requirement: Tests run without workspace secrets

The system SHALL prepare test replicas in a test-only mode with no real workspace secrets, skipping secret resolution and lookup while still validating extension manifests and configuration. A live serving replica SHALL reject any request carrying mocks, and public invoke SHALL never set test mode or mocks.

#### Scenario: A missing secret does not block a test

- **GIVEN** an application whose live boundary references a secret absent from the workspace
- **WHEN** a test case runs with mocked capabilities
- **THEN** the test prepares and runs without resolving the secret

#### Scenario: A live replica refuses mocks

- **GIVEN** a live serving replica
- **WHEN** a request carries mock rules
- **THEN** it is rejected with `bad_spec`

### Requirement: Unmatched calls follow an explicit policy

The system SHALL apply an unmatched-call policy per test case: fail external capabilities by default, pass through in-memory `fs` and `io` by default, and allow `fail_all` or `passthrough` explicitly. An unmatched call under `fail` SHALL fail with `mock_unmatched` and MUST NOT execute the real operation.

#### Scenario: An unmocked external call fails

- **GIVEN** the default policy and no rule for `net.post`
- **WHEN** the code posts
- **THEN** the case fails with `mock_unmatched` and no request is sent

### Requirement: Mock activity is observable and assertable

The system SHALL record bounded mock calls per turn with target, rule index, outcome and a bounded argument summary, and SHALL fail the case with `mock_assertion` when a rule's expected call count does not match. Mock payloads SHALL never enter logs or audit.

#### Scenario: Expected count mismatch fails

- **GIVEN** a rule expecting one call that matched twice
- **WHEN** the case completes
- **THEN** it fails with expected and actual counts

### Requirement: Test suites are bound to versions

The system SHALL keep the working suite on the draft and SHALL invalidate a passed suite run when either code or tests change. Publishing SHALL require a passed run for the exact candidate and tests digest when tests exist, and SHALL snapshot the tests and run onto the release. Compare, restore and rollback SHALL carry the corresponding test snapshots.

#### Scenario: Editing a test invalidates the gate

- **GIVEN** a passed suite for the current draft
- **WHEN** a test case is edited
- **THEN** publish is blocked until the suite runs again

#### Scenario: Restore brings back the old tests

- **GIVEN** release v1 with its test suite
- **WHEN** v1 is restored into the draft
- **THEN** v1's test cases replace the draft's working suite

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

### Requirement: Draft run trace includes interrupt steps

A draft run SHALL retain the ordered section trace for every step, including handler steps after an interrupt resume, and SHALL expose it to the console.

#### Scenario: A resumed step has its own trace

- **GIVEN** a run that resumed a handler
- **WHEN** the run result is read
- **THEN** the handler step's sections are present in the trace

### Requirement: Draft test results include a section trace

An application draft test SHALL return the ordered sections initialized by the run and whether each succeeded or failed.

#### Scenario: A draft test reports executed sections

- **GIVEN** an application with main and a provider section
- **WHEN** the draft is tested
- **THEN** the result lists the provider and main sections with their status
