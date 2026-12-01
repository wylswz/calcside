# Spec Delta

## ADDED Requirements

### Requirement: Draft test results include a section trace

An application draft test SHALL return the ordered sections initialized by the run and whether each succeeded or failed.

#### Scenario: A draft test reports executed sections

- **GIVEN** an application with main and a provider section
- **WHEN** the draft is tested
- **THEN** the result lists the provider and main sections with their status
