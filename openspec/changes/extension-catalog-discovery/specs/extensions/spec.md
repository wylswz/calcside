# Spec Delta

## ADDED Requirements

### Requirement: The catalog is an immutable snapshot

The system SHALL build an immutable catalog snapshot at startup and refresh it with bounded concurrency and an explicit interval. Search and listing SHALL read the snapshot, never the filesystem or git, and SHALL NOT execute extension code. A failed refresh SHALL keep the last good snapshot and expose its staleness.

#### Scenario: Search does not touch live directories

- **GIVEN** a catalog snapshot built earlier
- **WHEN** a caller searches the catalog
- **THEN** results come from the snapshot and no extension tree is compiled

#### Scenario: A failed refresh keeps the old snapshot

- **GIVEN** a working snapshot and a refresh that fails
- **WHEN** the refresh completes
- **THEN** the old snapshot still serves and the catalog reports staleness

### Requirement: Contribution metadata is validated in CI

The system SHALL require nonempty description, category, license and maintainer metadata for `contrib` entries, SHALL bound every string and list, and SHALL run deterministic, credential-free checks in CI.

#### Scenario: Missing contrib metadata fails the check

- **GIVEN** a contrib extension without a license
- **WHEN** the contribution check runs
- **THEN** it fails and names the missing field

#### Scenario: Metadata bounds are enforced

- **GIVEN** a display name longer than the allowed limit
- **WHEN** the catalog admits the entry
- **THEN** admission fails with a diagnostic

### Requirement: Catalog identity and integrity come from verified bytes

The system SHALL compute metadata and integrity from the same bounded, immutable tree bytes that are validated and exported. Hashing a live directory and reading different bytes afterwards SHALL NOT be accepted as a revision guarantee.

#### Scenario: A changing directory cannot produce a mismatched revision

- **GIVEN** an extension tree being edited while it is admitted
- **WHEN** the catalog records the revision
- **THEN** the recorded sum matches the bytes that were validated
