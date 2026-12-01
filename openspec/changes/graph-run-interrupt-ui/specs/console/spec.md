# Spec Delta

## ADDED Requirements

### Requirement: Graph section run is a visible state machine

The application graph SHALL run the selected section's runnable entry, not the whole graph. It SHALL provide one Run section action only when the selected node has an entry and SHALL show the run as idle, running, waiting, succeeded or failed. Controls SHALL disable while a run is active and no action SHALL silently start a second run.

#### Scenario: A run cannot be started twice

- **GIVEN** a running graph section
- **WHEN** the user presses Run section again
- **THEN** no second run starts and the action remains disabled

### Requirement: Graph shows section-level execution trace

A draft run SHALL expose an ordered section trace per step. The graph SHALL mark executed sections, failing sections and dependency edges between executed sections. The trace SHALL accumulate across interrupt resume steps.

#### Scenario: Resume extends the path

- **GIVEN** a run waiting after main
- **WHEN** the interrupt is resumed
- **THEN** the handler section is added to the same trace and path

### Requirement: Waiting and resume are first-class graph states

When a run waits, the graph SHALL show a fixed waiting card with the handler, interrupt id and resume action, and SHALL highlight the waiting section. Resume SHALL accept a JSON object event and continue the same run.

#### Scenario: Waiting does not look like success

- **GIVEN** a run paused on interrupt.wait
- **WHEN** the graph renders
- **THEN** it shows waiting, not succeeded, and offers Resume

### Requirement: Graph and Test panel share one run

The graph, the Test panel and the Inbox SHALL reflect the same run id and state for a draft run. A resume from any surface SHALL update all of them.

#### Scenario: Inbox resume updates the graph

- **GIVEN** a waiting draft run shown in the graph
- **WHEN** the interrupt is resumed from the Inbox
- **THEN** the graph leaves waiting and continues the trace

### Requirement: Blocked, failed and stale runs are explicit

A blocked graph SHALL disable Run and name the blocker. A failed run SHALL mark the failing section and keep the error visible. A run whose draft changed SHALL be labelled stale against the current draft.

#### Scenario: A stale trace is labelled

- **GIVEN** a completed graph run
- **WHEN** the draft is edited
- **THEN** the trace remains visible but is labelled stale
