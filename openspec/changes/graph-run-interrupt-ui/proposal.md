# Proposal

## Why

The graph currently offers a minimal Run draft action. It does not define the run state machine or interrupt interaction, so waiting, resume, cross-step trace and failure states are left to ad-hoc implementation.

## What Changes

- Define graph run as a first-class state machine.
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
