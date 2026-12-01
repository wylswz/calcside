# Proposal

## Why

The graph currently offers a minimal whole-draft Run action, while the code view runs a selected entry. It does not define the run state machine or interrupt interaction, so waiting, resume, cross-step trace and failure states are left to ad-hoc implementation.

## What Changes

- Define graph section run as a first-class state machine: the target is the selected section's runnable entry, not the whole graph.
- Define section-level execution trace, including interrupt steps.
- Define waiting/resume interaction and shared run state with Test and Inbox.
- Define blocked, failed, stale and layout behaviour.

## Capabilities

### New Capabilities

None.

### Modified Capabilities

- `console`: graph run and interrupt interaction.
- `applications`: section trace across draft run steps.

## Impact

ApplicationDetail, ApplicationNotebook, NotebookGraph, run progress and interrupt components.
