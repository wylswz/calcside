# Spec Delta

## ADDED Requirements

### Requirement: Open editors follow external draft changes

An open application editor SHALL adopt a newer server draft when its local draft is clean. When local changes exist, it SHALL NOT overwrite them and SHALL offer the existing reload confirmation.

#### Scenario: MCP edit appears in the console

- **GIVEN** an open, clean application editor
- **WHEN** MCP advances the draft version
- **THEN** the editor shows the new sections and version

#### Scenario: Local edits are preserved

- **GIVEN** an open editor with unsaved local changes
- **WHEN** MCP advances the draft version
- **THEN** the local draft stays and a reload prompt is shown
