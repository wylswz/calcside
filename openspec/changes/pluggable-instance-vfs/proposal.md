# Proposal

## Why

The VFS combines path rules, storage, quotas and Starlark bindings in one concrete implementation, so uploads and export reach into map internals and no backend can replace memory storage.

## What Changes

Extract a backend-neutral VFS contract with explicit byte, metadata, concurrency, atomicity and lifecycle semantics, adapt the memory backend, and prove it with one conformance suite. Disk and S3 backends remain future work.

## Capabilities

### New Capabilities

None.

### Modified Capabilities

- `instance-files`

## Impact

`internal/capability/fs`, instance browse/export accessors, quota accounting and the conformance suite.
