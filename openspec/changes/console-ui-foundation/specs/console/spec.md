# Spec Delta

## ADDED Requirements

### Requirement: Colour tokens have one representation

Every CSS colour token SHALL be a complete colour value consumed as `var(--token)`. The console MUST NOT wrap an already complete value in `rgb()`, and MUST NOT reference removed tokens.

#### Scenario: A token resolves to a valid colour

- **GIVEN** a component using a colour token
- **WHEN** the stylesheet is built
- **THEN** the declaration is a valid CSS colour and the token exists

### Requirement: Status has one five-tone meaning

The console SHALL map every status to exactly one semantic tone: ok (green), active (blue), warn (orange), danger (red) or mute (grey). `StatusIndicator` SHALL be the only component that paints status badges or dots.

#### Scenario: The same status looks the same everywhere

- **GIVEN** a ready application and a live release
- **WHEN** both statuses render
- **THEN** both use the ok tone and the shared indicator

### Requirement: Shared Radix primitives are the only interaction layer

Select, checkbox, disclosure, radio, dialog, tabs, menus, tooltips and popovers SHALL use the shared Radix wrappers. Native equivalents MUST NOT be introduced.

#### Scenario: A native select is rejected

- **GIVEN** a change adding `<select>`
- **WHEN** the UI checks run
- **THEN** the static guard fails

### Requirement: Icons follow one visual specification

Icons SHALL come from lucide-react at 16px or 20px with 1.5 stroke width and optical centring. Hand-written inline SVG icons MUST NOT be added.

#### Scenario: Icon and text share an optical centre

- **GIVEN** a compact status row with an icon and text
- **WHEN** the row renders
- **THEN** the icon's centre is within 1.5px of the text optical centre

### Requirement: Navigation and actions have one hierarchy

Desktop navigation SHALL default to a labelled 200px sidebar and collapse to a 48px tooltip rail with persisted state. The page header SHALL own the primary action; destructive actions SHALL live in a More or row overflow menu.

#### Scenario: Collapsing navigation preserves orientation

- **GIVEN** the expanded sidebar
- **WHEN** the user collapses it
- **THEN** every icon exposes a tooltip and the state survives reload

#### Scenario: Delete is not a bare row button

- **GIVEN** an application list row
- **WHEN** the row actions render
- **THEN** Delete is inside the overflow menu, not a red inline button

### Requirement: Code and diagnostics use the shared domain components

JSON input SHALL use `JsonEditor`; code diffs SHALL use `CodeDiffView`; readiness findings SHALL use `FindingList`; grant changes SHALL use `GrantDiffCard`. Raw JSON snapshots MAY appear only inside a secondary Disclosure.

#### Scenario: JSON input has editor affordances

- **GIVEN** a schema or request JSON field
- **WHEN** the user edits it
- **THEN** syntax highlighting, parse errors and Format are available

### Requirement: Theme is explicit and persisted

The console SHALL offer Light, Dark and System, apply the choice before first paint and persist it.

#### Scenario: Theme survives reload

- **GIVEN** the user selects Dark
- **WHEN** the page reloads
- **THEN** Dark is applied without a flash of the previous theme

### Requirement: Geometry is intentional

A rounded rectangle MUST NOT be placed between two parallel divider lines. Nested rounded corners SHALL be concentric and circular with equal gaps. Paint-only states MUST NOT move geometry.

#### Scenario: A section row has no accidental card

- **GIVEN** a section row between two dividers
- **WHEN** the row renders
- **THEN** it is flush, with no rounded card border between the lines

### Requirement: Empty states explain the next action

A zero-data list or panel SHALL show the concept, why it is empty and the next permitted action. A bare sentence is insufficient.

#### Scenario: An empty list offers a next step

- **GIVEN** no applications
- **WHEN** the list renders
- **THEN** it explains what an application is and offers New application when permitted
