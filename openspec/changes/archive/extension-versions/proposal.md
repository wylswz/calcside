# Proposal

## Why

An extension was identified only by a source string, so catalog entries and the console could not distinguish one revision from another even though artifacts were content-addressed.

## What Changes

Make versions first-class: canonical `family@version` sources, a required local `<root>/<extension>/<version>/` layout, immutable `(family, version) -> sum` bindings, one catalog record per version, and an explicit console version menu.

## Capabilities

### New Capabilities

- `extensions`

Requirements are consolidated in `openspec/specs/`; this archived change records the history and the original design.

### Modified Capabilities

None.

## Impact

Extension identity and resolution, artifact store, version bindings, catalog API, console picker and migration.
