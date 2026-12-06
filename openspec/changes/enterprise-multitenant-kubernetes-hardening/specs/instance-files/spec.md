# Spec Delta

## ADDED Requirements

### Requirement: Artifact preview snapshots use shared short-lived storage

HTML preview snapshots SHALL be stored in shared runtime object storage or an equivalent multi-replica store with a short TTL. A preview created through one API replica SHALL be retrievable through any other API replica until expiry.

#### Scenario: Preview works across API replicas

- **GIVEN** at least two API replicas sharing configured object storage
- **WHEN** a preview is created through one replica and opened through another
- **THEN** the preview response succeeds

#### Scenario: Expired snapshots are not served

- **GIVEN** a preview snapshot older than its TTL
- **WHEN** it is requested
- **THEN** the response reports that the preview is unavailable and no stale snapshot is served

### Requirement: File-count quotas count every VFS entry

The VFS SHALL enforce a configured maximum entry count consistently for files and directories, including directories created implicitly. The configured maximum SHALL be validated and clamped before an instance starts.

#### Scenario: Empty directories count toward quota

- **GIVEN** an instance near its file-entry quota
- **WHEN** a script creates nested empty directories that would exceed the quota
- **THEN** creation fails with a quota error before the entries are committed

#### Scenario: An invalid file-count ceiling is rejected

- **GIVEN** a spec whose `fs` file-count limit exceeds the server maximum
- **WHEN** the instance is created
- **THEN** the limit is clamped or rejected according to the API contract and never silently unlimited
