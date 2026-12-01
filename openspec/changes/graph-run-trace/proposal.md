# Proposal

## Why

The application graph is read-only. Running a draft requires leaving the graph, and the result does not show which sections executed.

## What Changes

- Add a Run draft action to the application graph.
- Preserve a section-level execution trace in the application test result.
- Paint executed sections and their dependency path on the graph after a run.

## Capabilities

### New Capabilities

None.

### Modified Capabilities

- `console`: graph run action and execution-path painting.
- `applications`: draft test results carry the section trace.

## Impact

Engine/runtime ProgramResult, application test RunView, NotebookGraph and ApplicationDetail.
