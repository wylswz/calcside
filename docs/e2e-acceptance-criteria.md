# Calcside End-to-End Automated Acceptance Criteria

This document defines the automated end-to-end acceptance criteria covering the six enterprise & agent-readiness capabilities (`#64`, `#65`, `#66`, `#67`, `#68`, `#69`). The same automated suite (`scripts/e2e-live-acceptance.py`) runs against both a local Calcside stack and a Google Cloud deployment using real external API keys supplied solely through environment variables (`DEEPSEEK_API_KEY`, `OPENAI_API_KEY`, `TAVILY_API_KEY` — never logged or printed).

## Acceptance Criteria Matrix

| ID | Capability / Issue | Automated Verification Checks | Pass Condition |
| :--- | :--- | :--- | :--- |
| **AC-01** | **Per-Extension Connections** ([#67](https://github.com/wylswz/calcside/issues/67)) | Create `tavily-live` connection via `POST /api/v1/connections` with `$TAVILY_API_KEY`; list via `GET /api/v1/connections`; update non-secret config via `PUT /api/v1/connections/{id}`. | `allowed_domains` auto-derived (`api.tavily.com`); `secret_fields` contains `api_key`; plaintext secret never appears in any API response; secret preserved across non-secret updates. |
| **AC-02** | **Extension OAuth 2.0 PKCE** ([#65](https://github.com/wylswz/calcside/issues/65)) | Create `oauth2` connection for `contrib/github@0.2.0`; call `POST /api/v1/connections/{id}/oauth/start`; complete authorization callback against OAuth server (when local OAuth server is enabled); call `POST /api/v1/connections/{id}/oauth/revoke`. | `authorize_url` contains `code_challenge_method=S256` and `/api/v1/oauth/connections/callback`; callback seals token and sets `oauth_status=connected`; revoke clears token and sets `oauth_status=disconnected`. |
| **AC-03** | **LLM Native Tool Calling & Agent Loop** ([#64](https://github.com/wylswz/calcside/issues/64)) | Register real LLM provider (`deepseek` via `$DEEPSEEK_API_KEY` or `openai` via `$OPENAI_API_KEY`); create & publish `research-agent` using `ext.llm.extension_tools("tavily", ops=["search"])`, `ext.llm.respond(..., options={"tools": ...})`, live `ext.tavily.search(...)`, and `ext.llm.tool_result(...)`; invoke live release. | Model invokes `tavily__search`, receives real live search results, and returns a grounded final answer with `tool_calls_executed >= 1`; audit records `llm.respond` & `tavily.search` with zero key/prompt leakage. |
| **AC-04** | **MCP Dev vs Runtime Layering** ([#66](https://github.com/wylswz/calcside/issues/66)) | Connect to `/mcp/apps` with workspace key; call `tools/list` and invoke `research_agent` directly; connect to `/mcp/dev/applications/{id}` and `/mcp/apps/{id}` with an application-bound invoke-only key. | `/mcp/apps` lists published apps as typed tools with published `input_schema` and zero draft/instance tools; direct typed tool call succeeds; invoke-only key is rejected (`403`) on `/mcp/dev/applications/{id}` with pointer to `/mcp/apps/{id}` and succeeds on `/mcp/apps/{id}`. |
| **AC-05** | **End-User & Mixed Credentials** ([#69](https://github.com/wylswz/calcside/issues/69)) | Publish `mixed-research-agent` with `ext.llm` (`credential_mode: "workspace"`) and `ext.tavily` (`credential_mode: "caller"`); invoke without header; invoke attempting to override `llm`; invoke with `X-Calcside-Credentials` carrying `$TAVILY_API_KEY`. | Missing header fails with `400 missing_caller_credentials` naming `tavily.api_key`; overriding `llm` rejected (`400`); valid mixed call succeeds end-to-end against real LLM + Tavily APIs with zero credential persistence or output leakage. |
| **AC-06** | **Platform-Neutral Triggers + GitHub Webhook** ([#68](https://github.com/wylswz/calcside/issues/68)) | Create `github` webhook trigger on published app (`events: ["issues"]`, `actions: ["opened"]`); send forged signature, signed `ping`, signed filtered `closed`, signed matching `opened`, and duplicate `X-GitHub-Delivery`; query `/api/v1/triggers/{id}/deliveries`. | Forged returns `401`; `ping` returns `200 ping:true` without run; `closed` returns `filtered`; `opened` returns `dispatched` with real `run_id`; duplicate returns `deduplicated` without second run; deliveries list matches. |
| **AC-07** | **Browser Console UI Verification** | Open Console in Chrome against live server: inspect Workspace → Connections (including OAuth 2.0 Redirect URL), Application → Triggers modal, and Application → API key modal (`/mcp/apps/{id}` vs `/mcp/dev/applications/{id}`). | Zero console/page errors; all created resources render cleanly; Redirect URL, Webhook URL, and layered MCP endpoints match the backend contract. |

## Running the Automated Suite

```bash
# Against local server (dev mode or authenticated session/key)
python3 scripts/e2e-live-acceptance.py --base-url http://127.0.0.1:18787

# Against Google Cloud deployment
python3 scripts/e2e-live-acceptance.py --base-url https://<your-cloud-run-url> --admin-user <user> --admin-pass <pass>
```

> **Secret Hygiene**: `DEEPSEEK_API_KEY`, `OPENAI_API_KEY`, and `TAVILY_API_KEY` are read directly from `os.environ`, never printed to stdout/stderr, and asserted absent from all API responses, run outputs, and audit records.
