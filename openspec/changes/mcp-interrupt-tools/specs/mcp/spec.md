# Spec Delta

## ADDED Requirements

### Requirement: MCP exposes interrupt inspection and resume

Workspace and application MCP servers SHALL expose `list_interrupts`, `get_interrupt` and `resume_interrupt`. Every call SHALL go through the run service so access checks and audit match REST.

#### Scenario: An agent resolves a waiting run

- **GIVEN** a draft run waiting on interrupt.wait
- **WHEN** the agent calls list_interrupts, get_interrupt and resume_interrupt
- **THEN** the run resumes under the same authorization as the REST resume route
