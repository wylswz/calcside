# Proposal

## Why

A successful analysis left files in the sandbox with no way to inspect or take them away, so results were not a complete user workflow.

## What Changes

Add artifact preview, single-file download and all-or-nothing ZIP export. CSV renders as a table, text as source, HTML only on isolated preview origins; preview and export share permissions, redaction and bounded work.

## Capabilities

### New Capabilities

- `instance-files`

Requirements are consolidated in `openspec/specs/`; this archived change records the history and the original design.

### Modified Capabilities

None.

## Impact

File API, runtime export contract, fs accessors, preview cache, console artifact panel, Python SDK and browser coverage.
