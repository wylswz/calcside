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

### Requirement: Release review is the header primary action

The application header SHALL own Review & publish as the primary action. Delete SHALL live in a More menu, not beside the primary action.

#### Scenario: Publish is reachable from the header

- **GIVEN** an editable application
- **WHEN** the header renders
- **THEN** Review & publish is the primary action and Delete is in More

### Requirement: The release dialog leads with readiness

The release dialog SHALL show readiness findings before the diff, blockers first, each with a jump action. Publish SHALL remain disabled while a blocker exists.

#### Scenario: A blocker prevents publish

- **GIVEN** a missing required configuration
- **WHEN** the review opens
- **THEN** the blocker is shown first, its jump works, and Publish is disabled

### Requirement: Verification uses a clean session and useful input

The dialog SHALL verify the candidate in a clean session with the last successful input or a schema-derived example. It MUST NOT hardcode a sample input.

#### Scenario: One-click verification is useful

- **GIVEN** a draft with an input schema
- **WHEN** verification runs
- **THEN** the input is derived from the last success or schema, not a fixed world value

### Requirement: Release diffs are human-readable

The dialog SHALL show semantic grant changes with widening first and per-section code diffs. Raw JSON snapshots MUST NOT be the primary diff and MAY appear only in a secondary Disclosure.

#### Scenario: Widening is visible first

- **GIVEN** a release that adds network access
- **WHEN** the diff renders
- **THEN** the widening grant is above code changes and raw JSON is collapsed

### Requirement: Publishing is digest-bound

Publishing SHALL use the reviewed base and candidate digests and SHALL return 409 when either moved, refreshing the review instead of publishing different bits.

#### Scenario: A concurrent edit refreshes review

- **GIVEN** a review of candidate A
- **WHEN** the draft moves to candidate B before Publish
- **THEN** Publish fails with 409 and the dialog shows B

### Requirement: Test checks gate publish like CI

When test cases exist, the dialog SHALL show GitHub CI-style checks for the current candidate and SHALL keep Publish disabled until the suite passes.

#### Scenario: A failing case blocks publish

- **GIVEN** one failing test case
- **WHEN** checks finish
- **THEN** the failure is expanded with expected/actual evidence and Publish stays disabled

### Requirement: History exposes compare, restore and rollback

History SHALL show immutable versions, live marker, test snapshots, Compare, Restore draft and atomic Rollback live. Restore SHALL copy the selected version into the draft; Rollback SHALL move the live pointer.

#### Scenario: Rollback is not restore

- **GIVEN** an older live-eligible version
- **WHEN** the user chooses Rollback live
- **THEN** the live pointer moves atomically and the current draft is unchanged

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

### Requirement: The application graph can run the draft

The application graph SHALL offer a Run draft action and paint the section-level execution path from the resulting run.

#### Scenario: Running from the graph paints the path

- **GIVEN** the application graph
- **WHEN** the user runs the draft
- **THEN** executed sections are outlined and their dependency edges are highlighted
