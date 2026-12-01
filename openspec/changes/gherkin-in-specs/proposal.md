# Proposal

## Why

Gherkin is maintained twice: once in OpenSpec `#### Scenario` blocks and once in `web/features/**/*.feature`. The copies drift and reviewers cannot tell which one is authoritative.

## What Changes

- Make OpenSpec scenarios the only Gherkin source.
- Generate Cucumber feature files from OpenSpec specs at test time.
- Move the existing 14 acceptance scenarios into their owning specs.
- Delete `web/features/`.
- Update OpenSpec and repository instructions.

## Capabilities

### New Capabilities

None.

### Modified Capabilities

None. This is test tooling and documentation; no system behavior changes.

## Impact

`openspec/config.yaml`, `AGENTS.md`, `web/cucumber.mjs`, a new spec-to-feature generator, and the five existing feature files.
