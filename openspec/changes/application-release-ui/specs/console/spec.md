# Spec Delta

## ADDED Requirements

### Requirement: Release review is the header primary action

The application header SHALL own Review & publish as the primary action. Delete SHALL live in a More menu, not beside the primary action.

#### Scenario: Publish is reachable from the header

- **GIVEN** an editable application
- **WHEN** the header renders
- **THEN** Review & publish is the primary action and Delete is in More

### Requirement: The release dialog leads with readiness

The release dialog SHALL show readiness findings before the diff, blockers first, each with a jump action. Publish SHALL remain disabled while a blocker exists.

#### Scenario: A blocker prevents publish

- **GIVEN** a missing required configuration
- **WHEN** the review opens
- **THEN** the blocker is shown first, its jump works, and Publish is disabled

### Requirement: Verification uses a clean session and useful input

The dialog SHALL verify the candidate in a clean session with the last successful input or a schema-derived example. It MUST NOT hardcode a sample input.

#### Scenario: One-click verification is useful

- **GIVEN** a draft with an input schema
- **WHEN** verification runs
- **THEN** the input is derived from the last success or schema, not a fixed world value

### Requirement: Release diffs are human-readable

The dialog SHALL show semantic grant changes with widening first and per-section code diffs. Raw JSON snapshots MUST NOT be the primary diff and MAY appear only in a secondary Disclosure.

#### Scenario: Widening is visible first

- **GIVEN** a release that adds network access
- **WHEN** the diff renders
- **THEN** the widening grant is above code changes and raw JSON is collapsed

### Requirement: Publishing is digest-bound

Publishing SHALL use the reviewed base and candidate digests and SHALL return 409 when either moved, refreshing the review instead of publishing different bits.

#### Scenario: A concurrent edit refreshes review

- **GIVEN** a review of candidate A
- **WHEN** the draft moves to candidate B before Publish
- **THEN** Publish fails with 409 and the dialog shows B

### Requirement: Test checks gate publish like CI

When test cases exist, the dialog SHALL show GitHub CI-style checks for the current candidate and SHALL keep Publish disabled until the suite passes.

#### Scenario: A failing case blocks publish

- **GIVEN** one failing test case
- **WHEN** checks finish
- **THEN** the failure is expanded with expected/actual evidence and Publish stays disabled

### Requirement: History exposes compare, restore and rollback

History SHALL show immutable versions, live marker, test snapshots, Compare, Restore draft and atomic Rollback live. Restore SHALL copy the selected version into the draft; Rollback SHALL move the live pointer.

#### Scenario: Rollback is not restore

- **GIVEN** an older live-eligible version
- **WHEN** the user chooses Rollback live
- **THEN** the live pointer moves atomically and the current draft is unchanged
