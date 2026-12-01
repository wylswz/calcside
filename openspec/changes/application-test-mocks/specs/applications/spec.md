# Spec Delta

## ADDED Requirements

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
