# Proposal

## Why

An agent could write files inside the sandbox but could not bring input files in, so every task that needed a CSV, JSON payload or fixture had to inline data in code.

## What Changes

Add a bounded single-file upload to the instance VFS: `PUT /api/v1/instances/{id}/files` with a 1 MiB ceiling, create-only default, explicit overwrite, receipt-style response, stable errors, SDK upload and a console upload queue with progress.

## Capabilities

### New Capabilities

- `instance-files`

Requirements are consolidated in `openspec/specs/`; this archived change records the history and the original design.

### Modified Capabilities

None.

## Impact

Public and worker APIs, runtime forwarding, VFS write, service authorization, audit, Python SDK, console artifact browser and browser tests.
