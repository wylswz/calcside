# Proposal

## Why

The create dialog exposed the storage shape (capabilities, extensions, policies, secrets, JSON) before the user had a reason to learn it, while the detail page gave the boundary, agent work and results equal visual weight.

## What Changes

Make creation a workspace with progressive configuration and a persistent review; make the detail page a supervision workspace; treat add-ons as console interactions over the existing spec; install add-ons only before creation; and keep progressive disclosure consistent with `help`.

## Capabilities

### New Capabilities

- `console`
- `execution`

Requirements are consolidated in `openspec/specs/`; this archived change records the history and the original design.

### Modified Capabilities

None.

## Impact

Console creation and detail pages, typed draft/serialization module, boundary summaries, next-step guidance and browser tests. No API or worker change.
