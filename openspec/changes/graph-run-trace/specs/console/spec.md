# Spec Delta

## ADDED Requirements

### Requirement: The application graph can run the draft

The application graph SHALL offer a Run draft action and paint the section-level execution path from the resulting run.

#### Scenario: Running from the graph paints the path

- **GIVEN** the application graph
- **WHEN** the user runs the draft
- **THEN** executed sections are outlined and their dependency edges are highlighted
