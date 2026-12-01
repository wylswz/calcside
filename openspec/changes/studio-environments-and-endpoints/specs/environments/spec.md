# Spec Delta

## Purpose

Studio separates drafting from serving: a project runs from scratch in every environment, and an endpoint serves one immutable release under its own access rule.

## ADDED Requirements

### Requirement: Studio runs every program from scratch

The system SHALL provide a Studio mode whose runs start with fresh globals and a fresh `/work` on every execution, in contrast to the playground that keeps state between runs. Studio runs SHALL NOT depend on residue from earlier runs.

#### Scenario: Studio state does not persist

- **GIVEN** a Studio project
- **WHEN** the same program runs twice
- **THEN** the second run starts without the first run's globals or files

### Requirement: Projects and environments are workspace resources

The system SHALL model a project as a set of `.star` files plus the instance spec it needs, and an environment as named configuration (variables and secrets). Every workspace SHALL have a `dev` environment, and owners SHALL be able to create others.

#### Scenario: A project runs in dev by default

- **GIVEN** a new project in a workspace
- **WHEN** it is run without naming an environment
- **THEN** it uses the workspace's `dev` environment

### Requirement: A release is immutable and an endpoint serves it

The system SHALL snapshot a project's files and spec into an immutable content-addressed release, and SHALL serve one release in one environment at an endpoint URL. The endpoint SHALL have its own access rule, separate from instance access.

#### Scenario: An endpoint serves the release, not the draft

- **GIVEN** a project with a live release and later draft edits
- **WHEN** a caller invokes the endpoint
- **THEN** the release's code runs

#### Scenario: Endpoint access is separate

- **GIVEN** a caller with no workspace membership but a valid endpoint credential
- **WHEN** the caller invokes the endpoint
- **THEN** the call is allowed while workspace APIs remain inaccessible
