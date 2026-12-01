# Spec Delta

## ADDED Requirements

### Requirement: Draft run trace includes interrupt steps

A draft run SHALL retain the ordered section trace for every step, including handler steps after an interrupt resume, and SHALL expose it to the console.

#### Scenario: A resumed step has its own trace

- **GIVEN** a run that resumed a handler
- **WHEN** the run result is read
- **THEN** the handler step's sections are present in the trace
