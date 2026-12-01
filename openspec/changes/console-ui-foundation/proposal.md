# Proposal

## Why

The console has strong interaction-stability invariants but no authoritative UI system spec. Tokens, status colours, primitives, icons, navigation, code editors, diffs, action hierarchy and geometry are implemented from conversation, so the same control drifts between pages.

## What Changes

- Define the console UI foundation as requirements: tokens, semantic status, Radix primitives, lucide icons, navigation, action hierarchy, code/diff components, themes, geometry and empty states.
- Make the shared components the only allowed path for each interaction.
- Add static guards and browser scenarios for the foundation.

## Capabilities

### New Capabilities

None.

### Modified Capabilities

- `console`: design-system, component, navigation, theme and geometry requirements.

## Impact

`web/src/ui/`, shared components, `material.css`, console shell, list pages, editors and interaction-stability checks.
