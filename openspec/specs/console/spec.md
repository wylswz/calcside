# Console Specification

## Purpose

Define the console's role as a supervision workspace for humans directing agents, and the interaction-stability invariants every UI change must preserve. The console shows the boundary, what happened, and the next action; the API remains the authority for every permission.

## Requirements

### Requirement: The console is organized for supervision

The system SHALL present instances as supervision workspaces: identity and status, the fixed boundary (abilities, rules, inputs by name, agent connection), the work (activity, code, outcomes, capability calls), and results. Ended instances SHALL show reviewable history and a `Create similar` action that opens a new draft without copying globals or files. The interface MUST NOT describe a new instance as restore, resume or install.

#### Scenario: Create similar starts a new instance

- **GIVEN** an ended instance
- **WHEN** the user chooses `Create similar`
- **THEN** a new configuration draft opens and no globals or files are copied

#### Scenario: Instance lists group by attention

- **GIVEN** live, failing and ended instances
- **WHEN** the list is displayed
- **THEN** entries appear in Needs attention, Live and Ended, with no instance shown twice

### Requirement: Creation is a workspace, not a modal

The system SHALL provide instance creation as a page with progressive configuration: name and lifetime, optional abilities, a persistent review of grants and constraints, and a next action. Selecting an ability SHALL reveal only its editor. The review SHALL show secret names but never values. Templates SHALL be local draft presets, not persisted products.

#### Scenario: Unrelated editors stay closed

- **GIVEN** the instance creation page
- **WHEN** the user selects the Files ability
- **THEN** the files editor opens and the network editor stays closed

#### Scenario: Review never shows secret values

- **GIVEN** a draft with a secret reference
- **WHEN** the review is displayed
- **THEN** only the secret name appears

### Requirement: Drafts never silently lose work

The system SHALL require confirmation before discarding populated input, and switching between structured and advanced JSON editing MUST NOT silently overwrite or drop fields. A draft SHALL preserve extension aliases, sources, sums, typed config, network hosts and methods, labels, limits, policy null-versus-empty semantics, and secret references. Sanitized inline secrets SHALL require replacement or removal before creation.

#### Scenario: Advanced mode round-trips fields

- **GIVEN** a populated structured draft
- **WHEN** the user switches to advanced JSON and back without edits
- **THEN** every field, including policy null-versus-empty, is preserved

#### Scenario: Closing a populated draft asks first

- **GIVEN** a draft with unsaved input
- **WHEN** the user navigates away
- **THEN** the console asks before discarding the draft

### Requirement: State styling is paint-only and never moves layout

The system SHALL keep hover, press, focus, open and selected states paint-only. These states MUST NOT change transform, size, spacing, border width, font metrics or generated content. Menus and popovers MUST NOT chase their trigger, and dialogs and dropdowns SHALL use the shared primitives.

#### Scenario: Hover does not shift a control

- **GIVEN** a button in the console
- **WHEN** the pointer hovers over it
- **THEN** its bounding box is unchanged and only paint changes

#### Scenario: A menu opens in place

- **GIVEN** a dropdown trigger near the viewport edge
- **WHEN** the menu opens
- **THEN** the trigger does not move and the menu is positioned without chasing it

### Requirement: Polled lists preserve shown order

The system SHALL keep the displayed order of a polled list stable while new items arrive, exposing new entries behind a `Show N new` control rather than reordering the list under the user's pointer. Destructive actions SHALL use the shared confirmation component.

#### Scenario: New runs do not reorder the list

- **GIVEN** a runs list being polled
- **WHEN** a new run arrives
- **THEN** existing rows keep their positions and a `Show N new` control appears

#### Scenario: Delete asks for confirmation

- **GIVEN** an instance the user can delete
- **WHEN** the user clicks delete
- **THEN** a confirmation is required before the request is sent

### Requirement: Labels change without resizing

The system SHALL use the shared label-swap primitive for state- or request-driven button labels, so a label change does not resize or move the control.

#### Scenario: A running label swaps in place

- **GIVEN** a primary action whose label changes from `Run` to `Running…`
- **WHEN** the state changes
- **THEN** the control keeps its geometry

### Requirement: The UI hides unusable controls but never authorizes

The system SHALL not render controls the user cannot use, while keeping the API authoritative. A viewer or view-only key SHALL see no run, configure or manage controls, and any direct request SHALL still be denied by the server.

#### Scenario: A viewer sees no create action

- **GIVEN** a viewer in a workspace
- **WHEN** the instance list is displayed
- **THEN** no create-instance control is rendered

#### Scenario: Hiding is not authorization

- **GIVEN** a viewer who constructs a create request directly
- **WHEN** the request reaches the API
- **THEN** it is denied with `forbidden`

### Requirement: Nested rounded corners are concentric

The system SHALL keep nested rounded corners concentric and circular: the gap SHALL be equal on both axes and the inner radius SHALL be the outer radius minus the gap, computed from shared custom properties. Elliptical radii MUST NOT compensate for unequal gaps.

#### Scenario: A nested card keeps even spacing

- **GIVEN** a rounded container with a rounded child inset by a uniform gap
- **WHEN** the corners render
- **THEN** the visual gap is equal on both axes and both corners are circular
