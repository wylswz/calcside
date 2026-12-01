# Spec Delta

## ADDED Requirements

### Requirement: The console offers a searchable extension library

The system SHALL provide a searchable extension library with categories, tags, icons and descriptions. Selecting an extension SHALL show its base-capability dependencies, network hosts, secret fields and configuration before it is added. A catalog failure SHALL be visible and retryable, never rendered as an empty catalog.

#### Scenario: Search narrows the library

- **GIVEN** a catalog with several categories
- **WHEN** the user searches for `tavily`
- **THEN** matching entries are shown with their category and description

#### Scenario: A failed catalog load is retryable

- **GIVEN** the catalog request fails
- **WHEN** the library renders
- **THEN** it shows the failure and a retry action instead of an empty list

### Requirement: Adding an extension shows what it may reach

The system SHALL require a review step that lists the extension's dependencies, hosts, secret fields and base capabilities before adding it. Adding an extension SHALL NOT silently grant a base capability or widen network hosts.

#### Scenario: Adding does not grant network

- **GIVEN** an extension that depends on `net`
- **WHEN** the user adds it to a draft without `net`
- **THEN** the review shows the missing grant and the draft does not gain `net`

### Requirement: The library is keyboard and narrow-layout safe

The system SHALL make the library navigable by keyboard and usable on narrow layouts without clipped primary actions or page-level horizontal scroll.

#### Scenario: Keyboard selection opens the review

- **GIVEN** the library focused
- **WHEN** the user selects an entry with the keyboard
- **THEN** the review opens and focus moves into it
