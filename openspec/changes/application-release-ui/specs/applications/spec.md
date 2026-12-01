# Spec Delta

## ADDED Requirements

### Requirement: Release evidence is immutable and reviewable

Every release SHALL retain its candidate digest, semantic changes, section diff and test-suite snapshot so review and history never rebuild different evidence.

#### Scenario: History shows the reviewed evidence

- **GIVEN** a published release
- **WHEN** its history entry is opened
- **THEN** the reviewed digest, diff and test snapshot are available
