# EP-0028: Application Development over MCP

- **Status:** Implemented
- **Created:** 2026-12-01
- **Related:** [EP-0025](../application-notebooks/design.md), [EP-0026](../notebook-release/design.md), [EP-0027](../../application-test-mocks/design.md)

## Problem

MCP reaches instance notebooks only (`/mcp`, `/mcp/instances/{id}`). An agent can prototype in a sandbox but cannot work on the persistent Application that will ship: it cannot read the draft's sections or graph, edit them, run the draft, keep regression cases, or ask whether the draft is releasable. API keys also cap at Run, so even a bound key cannot change a draft.

## Decisions

1. **One endpoint pinned to one application:** `/mcp/applications/{id}` (streamable HTTP, stateless). Tools act on the real draft — no copy, no promotion step.
2. **Tools** (all through `application.Service`, so REST and MCP share authorization, validation, normalization and audit):
   - `application` — name, versions, status, input/output schema, spec, sections in notebook order with entries, defines and reads (`name ← provider`), and graph diagnostics.
   - `read_section`, `write_section` (create/replace; `after` positions, `"^"` = first), `delete_section` (never `main`), `update_settings` (name, spec, schemas; `clear_*_schema` resets to the default open object).
   - `test` — one run of the current draft; `entry` is a debug call to another top-level one-argument function.
   - `list_test_cases`, `save_test_case`, `delete_test_case`, `run_test_cases`.
   - `check_release` — read-only release readiness.
3. **Concurrency:** every write reads the draft and saves with its version (`Update` CAS). An optional `version` argument makes a stale write fail instead of clobbering a console edit.
4. **Develop keys:** `POST /api/v1/keys` accepts `develop: true` with `application_id` (editor role required; not with `view_only`, `spec` or `instance_id`). `access.Checker.Application` raises such a key's ceiling to Configure for its bound application only; every other check keeps the Run ceiling. Invoke-only application keys are unchanged.
5. **Shipping stays human:** publish, publish-reviewed, rollback and delete go through `access.Checker.ApplicationRelease`, which refuses any API key. The MCP server has no tool for them.
6. **Console:** the Application page's *Create API key* dialog has *Allow agent development*; the one-time secret is shown with the endpoint and client snippets.

## Non-goals

- Creating applications or managing secrets/policies over MCP.
- Session-scoped (OAuth) MCP access.
