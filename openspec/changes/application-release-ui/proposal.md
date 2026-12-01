# Proposal

## Why

EP-0026's release review, readiness, semantic diff, history and rollback UI were designed in depth but remain only in design notes. The current console can drift back to raw JSON dumps and a secondary Publish action.

## What Changes

- Make Review & publish the application header primary action and move Delete into More.
- Define the release dialog: readiness first, clean-room verification, human-readable diff, digest binding and stale review handling.
- Define GitHub CI-style test checks when test cases exist.
- Define History, Compare, Restore draft and Rollback live.

## Capabilities

### New Capabilities

None.

### Modified Capabilities

- `console`: release review, readiness, verification, diff, test checks and history UI.
- `applications`: release review and history user-facing evidence.

## Impact

ApplicationDetail, PublishReviewDialog, TestChecksPanel, ReleaseHistory and release browser tests.
