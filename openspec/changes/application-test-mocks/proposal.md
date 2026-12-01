# Proposal

## Why

Application tests call real capabilities, depend on workspace secrets, and are a single floating list per application, so tests are flaky, costly and detached from the release they verified.

## What Changes

Mock capabilities uniformly at `Gate.Invoke`, run tests with zero real secrets, and bind test suites to draft versions and published releases so publish, compare, restore and rollback all carry the exact tests that passed.

## Capabilities

### New Capabilities

None.

### Modified Capabilities

- `applications`

## Impact

Gate mock router, test-only preparation, store and migrations, publish/restore/compare, API, console and SDK.
