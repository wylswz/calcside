# Design

The release flow is one dialog, not a detour. It opens with readiness and the candidate digest, then verification and the semantic/code diff. Blockers disable Publish; warnings remain visible. Verification uses a clean session and a useful default input (last successful input or a schema-derived example), never a hardcoded world.

The diff is human-readable: widening grants first, then per-section Starlark diffs. Raw JSON is a secondary Disclosure. Publish binds the reviewed candidate and base digests; a moved digest returns 409 and refreshes the review.

When test cases exist, the dialog shows GitHub CI-style checks. The publish action stays disabled until the current candidate's suite passes. History shows versions, test snapshots, live marker, Compare, Restore draft and atomic Rollback live.

Interaction stability: fixed-slot readiness/check rows; the footer never jumps; History uses held order and explicit reveal.
