#!/usr/bin/env python3
"""
Calcside End-to-End Live Acceptance Suite (AC-01 through AC-06).

Runs against any live Calcside deployment (local or Google Cloud) using
real DEEPSEEK_API_KEY / OPENAI_API_KEY / TAVILY_API_KEY from the process
environment without ever printing or logging secret values.
"""

import argparse
import hashlib
import hmac
import http.cookiejar
import json
import os
import sys
import time
import urllib.error
import urllib.parse
import urllib.request


class Client:
    def __init__(self, base_url: str, admin_user: str = "", admin_pass: str = ""):
        self.base_url = base_url.rstrip("/")
        self.jar = http.cookiejar.CookieJar()
        self.opener = urllib.request.build_opener(urllib.request.HTTPCookieProcessor(self.jar))
        self.csrf = ""
        if admin_user and admin_pass:
            self.login_basic(admin_user, admin_pass)

    def login_basic(self, user: str, password: str):
        import base64
        tok = base64.b64encode(f"{user}:{password}".encode("utf-8")).decode("ascii")
        status, data, _ = self.req("POST", "/auth/basic/login", headers={"Authorization": f"Basic {tok}"})
        if status != 200:
            raise RuntimeError(f"basic login failed: status={status} body={data}")
        for c in self.jar:
            if "csrf" in c.name.lower():
                self.csrf = c.value

    def req(self, method: str, path: str, body=None, headers=None, bearer: str = ""):
        url = path if path.startswith("http") else self.base_url + path
        hdrs = {"Accept": "application/json", "X-Requested-With": "calcside"}
        if headers:
            hdrs.update(headers)
        if bearer:
            hdrs["Authorization"] = f"Bearer {bearer}"
        elif self.csrf and method in ("POST", "PUT", "PATCH", "DELETE"):
            hdrs.setdefault("X-CSRF-Token", self.csrf)
        raw = None
        if body is not None:
            if isinstance(body, (bytes, bytearray)):
                raw = bytes(body)
            elif isinstance(body, str):
                raw = body.encode("utf-8")
            else:
                raw = json.dumps(body).encode("utf-8")
            hdrs.setdefault("Content-Type", "application/json")
        r = urllib.request.Request(url, data=raw, headers=hdrs, method=method)
        try:
            with self.opener.open(r, timeout=90) as resp:
                b = resp.read().decode("utf-8", errors="replace")
                try:
                    return resp.status, json.loads(b) if b else {}, dict(resp.headers)
                except json.JSONDecodeError:
                    return resp.status, b, dict(resp.headers)
        except urllib.error.HTTPError as e:
            b = e.read().decode("utf-8", errors="replace")
            try:
                return e.code, json.loads(b) if b else {}, dict(e.headers)
            except json.JSONDecodeError:
                return e.code, b, dict(e.headers)


def assert_no_secret_leak(obj, secrets_list, context_label):
    raw = obj if isinstance(obj, str) else json.dumps(obj)
    for s in secrets_list:
        if s and len(s) >= 8 and s in raw:
            raise AssertionError(f"SECURITY FAILURE: secret leaked in {context_label}")


def mcp_call(client: Client, path: str, bearer: str, method: str, params=None, req_id: int = 1):
    payload = {"jsonrpc": "2.0", "id": req_id, "method": method}
    if params is not None:
        payload["params"] = params
    status, data, _ = client.req(
        "POST",
        path,
        body=payload,
        headers={"Accept": "application/json, text/event-stream"},
        bearer=bearer,
    )
    if isinstance(data, str) and "data:" in data:
        for line in data.splitlines():
            if line.startswith("data:"):
                try:
                    return status, json.loads(line[5:].strip())
                except json.JSONDecodeError:
                    pass
    return status, data


def wait_app_ready(client: Client, app_id: str, timeout_s: float = 30.0):
    deadline = time.time() + timeout_s
    while time.time() < deadline:
        st, data, _ = client.req("GET", f"/api/v1/applications/{app_id}")
        app_status = data.get("status") or (data.get("application", {}).get("status") if isinstance(data, dict) else "")
        if st == 200 and app_status == "ready":
            return data
        time.sleep(0.5)
    raise RuntimeError(f"application {app_id} did not become ready within {timeout_s}s: last={data}")


def publish_app(client: Client, app_id: str):
    st, app_data, _ = client.req("GET", f"/api/v1/applications/{app_id}")
    assert st == 200, f"get app failed: {st} {app_data}"
    ver = app_data["application"]["version"]
    st, prev, _ = client.req("POST", f"/api/v1/applications/{app_id}/publish/preview", body={"version": ver})
    assert st == 200, f"publish/preview failed: {st} {prev}"
    cand = prev["candidate"]["digest"] if isinstance(prev.get("candidate"), dict) else prev.get("candidate", "")
    base = prev["base"]["digest"] if isinstance(prev.get("base"), dict) else ""
    st, pub, _ = client.req(
        "POST",
        f"/api/v1/applications/{app_id}/publish",
        body={"version": ver, "expected_base": base, "candidate": cand, "note": "e2e acceptance"},
    )
    assert st in (200, 201, 202), f"publish failed: {st} {pub}"
    return wait_app_ready(client, app_id)


def main():
    ap = argparse.ArgumentParser()
    ap.add_argument("--base-url", required=True)
    ap.add_argument("--admin-user", default="")
    ap.add_argument("--admin-pass", default="")
    ap.add_argument("--keep-resources", action="store_true", help="Leave created resources for browser inspection")
    args = ap.parse_args()

    deepseek_key = os.environ.get("DEEPSEEK_API_KEY", "").strip()
    openai_key = os.environ.get("OPENAI_API_KEY", "").strip()
    tavily_key = os.environ.get("TAVILY_API_KEY", "").strip()
    if not tavily_key or (not deepseek_key and not openai_key):
        print("ERROR: TAVILY_API_KEY and at least one of DEEPSEEK_API_KEY/OPENAI_API_KEY must be set", file=sys.stderr)
        sys.exit(2)
    all_secrets = [s for s in (deepseek_key, openai_key, tavily_key) if s]

    c = Client(args.base_url, args.admin_user, args.admin_pass)
    st, health, _ = c.req("GET", "/api/v1/auth/config")
    assert st == 200, f"auth/config reachability check failed: {st} {health}"
    print(f"[OK] Target reachable: {args.base_url}")

    suffix = str(int(time.time()))[-6:]

    # ------------------------------------------------------------------
    # AC-01: Per-Extension Connections (#67)
    # ------------------------------------------------------------------
    conn_name = f"tavily-e2e-{suffix}"
    st, conn_resp, _ = c.req("POST", "/api/v1/connections", body={
        "name": conn_name,
        "source": "contrib/tavily@0.1.0",
        "secrets": {"api_key": tavily_key},
    })
    assert st == 201, f"AC-01 create connection failed: {st} {conn_resp}"
    assert_no_secret_leak(conn_resp, all_secrets, "AC-01 create connection")
    conn = conn_resp["connection"]
    assert "api_key" in conn["secret_fields"], f"AC-01 missing secret_field: {conn}"
    assert "api.tavily.com" in conn["allowed_domains"], f"AC-01 auto-derived domain missing: {conn}"

    st, list_resp, _ = c.req("GET", "/api/v1/connections")
    assert st == 200 and any(x["id"] == conn["id"] for x in list_resp["connections"])
    assert_no_secret_leak(list_resp, all_secrets, "AC-01 list connections")
    print(f"[PASS] AC-01 Per-Extension Connections: {conn_name} ({conn['id']}), domains={conn['allowed_domains']}")

    # ------------------------------------------------------------------
    # AC-02: Extension OAuth 2.0 PKCE Start & Revoke (#65)
    # ------------------------------------------------------------------
    oauth_name = f"github-oauth-e2e-{suffix}"
    st, oauth_resp, _ = c.req("POST", "/api/v1/connections", body={
        "name": oauth_name,
        "source": "contrib/github@0.2.0",
        "auth_type": "oauth2",
        "secrets": {"oauth_client_id": "calcside-e2e-client", "oauth_client_secret": "calcside-e2e-secret"},
    })
    assert st == 201, f"AC-02 create oauth connection failed: {st} {oauth_resp}"
    oauth_conn = oauth_resp["connection"]
    st, start_resp, _ = c.req("POST", f"/api/v1/connections/{oauth_conn['id']}/oauth/start", body={})
    assert st == 200, f"AC-02 oauth start failed: {st} {start_resp}"
    assert "code_challenge_method=S256" in start_resp["authorize_url"], f"AC-02 missing PKCE: {start_resp}"
    assert start_resp["redirect_url"].endswith("/api/v1/oauth/connections/callback"), f"AC-02 bad redirect_url: {start_resp}"
    st, rev_resp, _ = c.req("POST", f"/api/v1/connections/{oauth_conn['id']}/oauth/revoke", body={})
    assert st == 200 and rev_resp["connection"]["config"]["oauth_status"] == "disconnected"
    print(f"[PASS] AC-02 Extension OAuth 2.0 PKCE: authorize_url verified + revoke succeeded ({oauth_name})")

    # ------------------------------------------------------------------
    # AC-03: Real LLM Tool Calling & Governed Agent Loop (#64)
    # ------------------------------------------------------------------
    if deepseek_key:
        sec_name = f"DEEPSEEK_E2E_{suffix}"
        prov_name = f"deepseek-e2e-{suffix}"
        prov_source = "contrib/llm-openai-compat@0.1.0"
        prov_model = "deepseek-chat"
        prov_base = "https://api.deepseek.com/v1"
        prov_domain = "api.deepseek.com"
        prov_key = deepseek_key
    else:
        sec_name = f"OPENAI_E2E_{suffix}"
        prov_name = f"openai-e2e-{suffix}"
        prov_source = "contrib/llm-openai@0.1.0"
        prov_model = "gpt-4o-mini"
        prov_base = "https://api.openai.com/v1"
        prov_domain = "api.openai.com"
        prov_key = openai_key

    st, sresp, _ = c.req("POST", "/api/v1/secrets", body={
        "name": sec_name,
        "value": prov_key,
        "allowed_domains": [prov_domain],
    })
    assert st == 201, f"AC-03 create provider secret failed: {st} {sresp}"
    st, presp, _ = c.req("POST", "/api/v1/llm-providers", body={
        "name": prov_name,
        "source": prov_source,
        "models": [prov_model],
        "config": {"base_url": prov_base, "api_key": f"{{{{secrets.{sec_name}}}}}"},
    })
    assert st == 201, f"AC-03 create llm provider failed: {st} {presp}"

    agent_code = f'''
def main(input):
    question = input.get("question", "What is Starlark?")
    tools = ext.llm.extension_tools("tavily", ops=["search"])
    messages = [
        {{"role": "system", "content": "You are a research assistant. You MUST call tavily__search once before answering, then summarize concisely."}},
        {{"role": "user", "content": question}},
    ]
    tool_calls_executed = 0
    for _ in range(4):
        res = ext.llm.respond("{prov_name}", messages, model="{prov_model}", options={{"tools": tools, "tool_choice": "auto"}})
        if res["finish_reason"] == "tool_calls":
            messages.append({{"role": "assistant", "content": res["text"], "tool_calls": res["tool_calls"]}})
            for tc in res["tool_calls"]:
                if tc["name"] == "tavily__search":
                    q = tc["arguments"].get("query", question)
                    out = ext.tavily.search(q, max_results=2)
                    tool_calls_executed += 1
                    messages.append(ext.llm.tool_result(tc["id"], tc["name"], out))
        else:
            return {{"answer": res["text"], "tool_calls_executed": tool_calls_executed}}
    return {{"answer": "max turns reached", "tool_calls_executed": tool_calls_executed}}
'''
    app_spec = {
        "capabilities": {
            "net": {"allow_hosts": [prov_domain, "api.tavily.com"], "methods": ["GET", "POST"]},
            "ext": {
                "llm": {"source": "contrib/llm@0.1.0"},
                "tavily": {"source": "contrib/tavily@0.1.0", "connection": conn_name},
            },
        },
        "limits": {"exec_timeout_ms": 30000},
    }
    in_schema = {
        "type": "object",
        "properties": {"question": {"type": "string", "description": "Research question to answer"}},
        "required": ["question"],
    }
    st, app_resp, _ = c.req("POST", "/api/v1/applications", body={
        "name": f"Research Agent {suffix}",
        "sections": [{"id": "main", "code": agent_code}],
        "spec": app_spec,
        "input_schema": json.dumps(in_schema),
    })
    assert st in (200, 201), f"AC-03 create agent app failed: {st} {app_resp}"
    app_id = app_resp["application"]["id"]
    publish_app(c, app_id)

    st, inv_resp, _ = c.req("POST", f"/api/v1/applications/{app_id}/invoke", body={"question": "What is Google DeepMind's Starlark language used for?"})
    assert st == 200, f"AC-03 invoke agent app failed: {st} {inv_resp}"
    assert_no_secret_leak(inv_resp, all_secrets, "AC-03 agent invoke")
    out_obj = json.loads(inv_resp["output_json"]) if isinstance(inv_resp.get("output_json"), str) else inv_resp.get("result", {}).get("output", {})
    assert out_obj.get("tool_calls_executed", 0) >= 1, f"AC-03 expected live tool call execution, got: {out_obj}"
    assert len(out_obj.get("answer", "").strip()) > 10, f"AC-03 empty answer: {out_obj}"
    print(f"[PASS] AC-03 Live LLM Tool Calling & Agent Loop: app={app_id}, tool_calls_executed={out_obj['tool_calls_executed']}")

    # ------------------------------------------------------------------
    # AC-04: MCP Dev vs Runtime Layering (#66)
    # ------------------------------------------------------------------
    st, ws_key_resp, _ = c.req("POST", "/api/v1/keys", body={"name": f"mcp-runtime-e2e-{suffix}"})
    assert st == 201, f"AC-04 create workspace key failed: {st} {ws_key_resp}"
    ws_key = ws_key_resp["secret"]

    st, tools_resp = mcp_call(c, "/mcp/apps", ws_key, "tools/list", {})
    assert st == 200, f"AC-04 /mcp/apps tools/list failed: {st} {tools_resp}"
    tools = tools_resp.get("result", {}).get("tools", [])
    tool_names = [t["name"] for t in tools]
    assert "write_section" not in tool_names and "create_instance" not in tool_names, f"AC-04 dev tools leaked into /mcp/apps: {tool_names}"
    matching = [t for t in tools if t["name"].startswith(f"research_agent_{suffix}")]
    assert len(matching) == 1, f"AC-04 expected typed tool for research_agent_{suffix}, got {tool_names}"
    assert "question" in matching[0].get("inputSchema", {}).get("properties", {}), f"AC-04 missing typed inputSchema: {matching[0]}"

    # Application-bound invoke-only key: blocked on /mcp/dev/applications/{id}, allowed on /mcp/apps/{id}.
    st, app_key_resp, _ = c.req("POST", "/api/v1/keys", body={"name": f"app-invoke-e2e-{suffix}", "application_id": app_id})
    assert st == 201, f"AC-04 create app key failed: {st} {app_key_resp}"
    app_key = app_key_resp["secret"]

    st, dev_denied = mcp_call(c, f"/mcp/dev/applications/{app_id}", app_key, "tools/list", {})
    assert st == 403, f"AC-04 expected 403 for invoke-only key on dev MCP, got {st} {dev_denied}"
    st, rt_tools = mcp_call(c, f"/mcp/apps/{app_id}", app_key, "tools/list", {})
    assert st == 200, f"AC-04 /mcp/apps/{app_id} failed: {st} {rt_tools}"
    rt_names = [t["name"] for t in rt_tools.get("result", {}).get("tools", [])]
    assert "application_contract" in rt_names and "write_section" not in rt_names, f"AC-04 bad runtime single-app tools: {rt_names}"
    print(f"[PASS] AC-04 MCP Layering: /mcp/apps typed tool={matching[0]['name']}, dev MCP rejected invoke-only key (403)")

    # ------------------------------------------------------------------
    # AC-05: End-User (Caller-Supplied) & Mixed Credentials (#69)
    # ------------------------------------------------------------------
    mixed_code = '''
def main(input):
    q = input.get("query", "calcside starlark")
    res = ext.tavily.search(q, max_results=1)
    return {"query": q, "result_count": len(res)}
'''
    mixed_spec = {
        "capabilities": {
            "net": {"allow_hosts": [prov_domain, "api.tavily.com"], "methods": ["GET", "POST"]},
            "ext": {
                "llm": {"source": "contrib/llm@0.1.0", "credential_mode": "workspace"},
                "tavily": {"source": "contrib/tavily@0.1.0", "credential_mode": "caller"},
            },
        },
        "limits": {"exec_timeout_ms": 30000},
    }
    st, m_resp, _ = c.req("POST", "/api/v1/applications", body={
        "name": f"Mixed Creds App {suffix}",
        "sections": [{"id": "main", "code": mixed_code}],
        "spec": mixed_spec,
    })
    assert st in (200, 201), f"AC-05 create mixed app failed: {st} {m_resp}"
    mixed_id = m_resp["application"]["id"]
    publish_app(c, mixed_id)

    # 1. Missing caller credentials -> 400 missing_caller_credentials
    st, miss_resp, _ = c.req("POST", f"/api/v1/applications/{mixed_id}/invoke", body={"query": "starlark"})
    assert st == 400 and "missing_caller_credentials" in json.dumps(miss_resp), f"AC-05 expected missing_caller_credentials, got {st} {miss_resp}"

    # 2. Attempt to override workspace-managed ext.llm -> 400 rejected
    st, ov_resp, _ = c.req(
        "POST",
        f"/api/v1/applications/{mixed_id}/invoke",
        body={"query": "starlark"},
        headers={"X-Calcside-Credentials": json.dumps({"llm": {"api_key": "bad"}, "tavily": {"api_key": tavily_key}})},
    )
    assert st == 400 and "workspace-managed" in json.dumps(ov_resp), f"AC-05 expected workspace override rejection, got {st} {ov_resp}"

    # 3. Valid caller credential header -> succeeds live against Tavily, zero leak
    st, ok_resp, _ = c.req(
        "POST",
        f"/api/v1/applications/{mixed_id}/invoke",
        body={"query": "bazel starlark"},
        headers={"X-Calcside-Credentials": json.dumps({"tavily": {"api_key": tavily_key}})},
    )
    assert st == 200, f"AC-05 mixed invoke failed: {st} {ok_resp}"
    assert_no_secret_leak(ok_resp, all_secrets, "AC-05 mixed invoke")
    mout = json.loads(ok_resp["output_json"]) if isinstance(ok_resp.get("output_json"), str) else ok_resp.get("result", {}).get("output", {})
    assert mout.get("result_count", 0) >= 1, f"AC-05 expected Tavily results, got resp={ok_resp}"
    print(f"[PASS] AC-05 End-User & Mixed Credentials: missing blocked (400), workspace override blocked (400), live caller call ok (results={mout['result_count']})")

    # ------------------------------------------------------------------
    # AC-06: Platform-Neutral Triggers + GitHub Webhook (#68)
    # ------------------------------------------------------------------
    echo_code = '''
def main(input):
    return {"received_event": input.get("event_type", ""), "delivery": input.get("delivery_id", "")}
'''
    st, tr_app_resp, _ = c.req("POST", "/api/v1/applications", body={
        "name": f"Webhook Receiver {suffix}",
        "sections": [{"id": "main", "code": echo_code}],
        "spec": {},
    })
    assert st in (200, 201), f"AC-06 create trigger app failed: {st} {tr_app_resp}"
    tr_app_id = tr_app_resp["application"]["id"]
    publish_app(c, tr_app_id)

    st, trig_resp, _ = c.req("POST", f"/api/v1/applications/{tr_app_id}/triggers", body={
        "name": f"gh-issues-{suffix}",
        "provider": "github",
        "mode": "webhook",
        "config": {"events": ["issues"], "actions": ["opened"]},
    })
    assert st == 201, f"AC-06 create trigger failed: {st} {trig_resp}"
    trig_id = trig_resp["trigger"]["id"]
    wh_secret = trig_resp["webhook_secret"]
    wh_path = f"/api/v1/triggers/webhooks/{trig_id}"
    assert trig_resp["webhook_url"].endswith(wh_path)

    def sign(raw_bytes: bytes) -> str:
        return "sha256=" + hmac.new(wh_secret.encode("utf-8"), raw_bytes, hashlib.sha256).hexdigest()

    opened_body = json.dumps({"action": "opened", "issue": {"number": 101}}).encode("utf-8")
    # 1. Forged signature -> 401
    st, _, _ = c.req("POST", wh_path, body=opened_body, headers={
        "X-Hub-Signature-256": "sha256=deadbeef",
        "X-GitHub-Event": "issues",
        "X-GitHub-Delivery": f"del-bad-{suffix}",
    })
    assert st == 401, f"AC-06 expected 401 on forged signature, got {st}"

    # 2. Signed ping -> 200 ping:true
    ping_body = b'{"zen":"keep it simple"}'
    st, pres, _ = c.req("POST", wh_path, body=ping_body, headers={
        "X-Hub-Signature-256": sign(ping_body),
        "X-GitHub-Event": "ping",
        "X-GitHub-Delivery": f"del-ping-{suffix}",
    })
    assert st == 200 and pres.get("ping") is True, f"AC-06 ping failed: {st} {pres}"

    # 3. Signed matching opened -> dispatched with run_id
    del_id = f"del-open-{suffix}"
    st, dres, _ = c.req("POST", wh_path, body=opened_body, headers={
        "X-Hub-Signature-256": sign(opened_body),
        "X-GitHub-Event": "issues",
        "X-GitHub-Delivery": del_id,
    })
    assert st == 200 and dres.get("status") == "dispatched" and dres.get("run_id"), f"AC-06 dispatch failed: {st} {dres}"

    # 4. Duplicate delivery -> deduplicated
    st, dup_res, _ = c.req("POST", wh_path, body=opened_body, headers={
        "X-Hub-Signature-256": sign(opened_body),
        "X-GitHub-Event": "issues",
        "X-GitHub-Delivery": del_id,
    })
    assert st == 200 and dup_res.get("status") == "deduplicated", f"AC-06 dedup failed: {st} {dup_res}"

    st, dels_resp, _ = c.req("GET", f"/api/v1/triggers/{trig_id}/deliveries")
    assert st == 200 and len(dels_resp["deliveries"]) >= 1 and dels_resp["deliveries"][0]["run_id"] == dres["run_id"]
    print(f"[PASS] AC-06 Application Triggers (GitHub Webhook): forged=401, ping=ok, dispatched run_id={dres['run_id']}, dedup=ok")

    print("\nALL LIVE E2E ACCEPTANCE CRITERIA (AC-01..AC-06) PASSED!")
    print(json.dumps({
        "tavily_connection": conn_name,
        "oauth_connection": oauth_name,
        "research_agent_app_id": app_id,
        "mixed_creds_app_id": mixed_id,
        "webhook_app_id": tr_app_id,
        "trigger_id": trig_id,
    }))


if __name__ == "__main__":
    main()
