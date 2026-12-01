package mcp

import (
	"context"
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"slices"
	"strings"
	"testing"
	"time"

	sdkmcp "github.com/modelcontextprotocol/go-sdk/mcp"

	"calcside/cmd/calcside/internal/audit"
	"calcside/cmd/calcside/internal/auth"
	"calcside/cmd/calcside/internal/service"
	"calcside/cmd/calcside/internal/service/access"
	"calcside/cmd/calcside/internal/service/application"
	"calcside/cmd/calcside/internal/service/iam"
	runsvc "calcside/cmd/calcside/internal/service/run"
	"calcside/cmd/calcside/internal/service/sandbox"
	"calcside/cmd/calcside/internal/service/vault"
	"calcside/internal/capability"
	capio "calcside/internal/capability/io"
	"calcside/internal/engine"
	"calcside/internal/runtime/instance"
	"calcside/internal/store"
	"calcside/internal/store/storetest"
	"calcside/internal/types"
)

type appEnv struct {
	srv   *httptest.Server
	apps  *application.Service
	iam   *iam.Service
	owner service.Actor
}

func newAppEnv(t *testing.T) *appEnv {
	t.Helper()
	ctx := context.Background()
	st, err := store.Open(ctx, "sqlite", storetest.SQLite(t))
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { st.Close() })
	reg := capability.NewRegistry()
	reg.Register(capio.Factory())
	limits := capability.ServerLimits{DefaultTTL: 15 * time.Minute, MaxTTL: 24 * time.Hour, MaxExecTimeout: 5 * time.Minute, MaxFSQuotaBytes: 256 << 20}
	mgr := instance.New(instance.Options{Engine: engine.New(8), Registry: reg, Limits: limits, EvalTimeout: time.Second, ReapInterval: time.Hour})
	t.Cleanup(mgr.StopReaper)
	rec := audit.NewRecorder(st)
	t.Cleanup(rec.Close)
	ac := access.New(st)
	sbx := sandbox.New(sandbox.Options{Store: st, Runtime: mgr, Secrets: vault.New(st, nil, ac), Audit: rec, Registry: reg, Limits: limits, Access: ac, MaxInstancesPerUser: 10})
	runs, err := runsvc.New(runsvc.Options{Store: st, Runtime: mgr, Sandbox: sbx, Access: ac, Audit: rec})
	if err != nil {
		t.Fatal(err)
	}
	apps, err := application.New(application.Options{Store: st, Runtime: mgr, Sandbox: sbx, Access: ac, Audit: rec, MaxPerUser: 4, Runs: runs})
	if err != nil {
		t.Fatal(err)
	}
	authsvc := auth.NewService(st, false)
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if p, err := authsvc.Resolve(r.Context(), r); err == nil && p != nil {
			r = r.WithContext(auth.WithPrincipal(r.Context(), p))
		}
		ApplicationHandler(apps, ac, strings.TrimPrefix(r.URL.Path, "/mcp/applications/"), nil).ServeHTTP(w, r)
	}))
	t.Cleanup(srv.Close)
	u, _ := st.UpsertUserByEmail(ctx, "dev@x.com", "", "")
	owner := service.Actor{UserID: u.ID, WorkspaceID: store.PersonalWorkspaceID(u.ID), Kind: types.AuthSession}
	return &appEnv{srv: srv, apps: apps, iam: iam.New(st, ac, sbx, 10, nil), owner: owner}
}

func (e *appEnv) app(t *testing.T, name string) string {
	t.Helper()
	v, err := e.apps.Create(context.Background(), e.owner, application.CreateRequest{Name: name})
	if err != nil {
		t.Fatal(err)
	}
	return v.Application.ID
}

func (e *appEnv) key(t *testing.T, appID string, develop bool) string {
	t.Helper()
	_, secret, err := e.iam.CreateKey(context.Background(), e.owner, "k", 0, nil, 0, false, "", appID, develop, store.KeyACL{})
	if err != nil {
		t.Fatal(err)
	}
	return secret
}

func (e *appEnv) url(id string) string { return e.srv.URL + "/mcp/applications/" + id }

func call(t *testing.T, cs *sdkmcp.ClientSession, name string, args any) (string, bool) {
	t.Helper()
	res, err := cs.CallTool(context.Background(), &sdkmcp.CallToolParams{Name: name, Arguments: args})
	if err != nil {
		t.Fatalf("%s: %v", name, err)
	}
	return toolText(t, res), res.IsError
}

func TestApplicationMCPAuthorization(t *testing.T) {
	e := newAppEnv(t)
	id, other := e.app(t, "a"), e.app(t, "b")
	invokeCS := connect(t, e.url(id), e.key(t, id, false))
	invokeTools := mustTools(t, invokeCS)
	for _, want := range []string{"application", "invoke"} {
		if !slices.Contains(invokeTools, want) {
			t.Fatalf("invoke-only key missing %s: %v", want, invokeTools)
		}
	}
	for _, gone := range []string{"write_section", "delete_section", "update_settings", "test", "run_test_cases", "check_release"} {
		if slices.Contains(invokeTools, gone) {
			t.Fatalf("invoke-only key exposed %s: %v", gone, invokeTools)
		}
	}
	if code := postInitialize(t, e.url(id), e.key(t, other, true)); code != http.StatusNotFound {
		t.Fatalf("develop key bound elsewhere: %d", code)
	}
	if code := postInitialize(t, e.url(id), "cs_bogus"); code != http.StatusUnauthorized {
		t.Fatalf("bad key: %d", code)
	}
	// develop needs an application binding and cannot mix with view_only.
	if _, _, err := e.iam.CreateKey(context.Background(), e.owner, "k", 0, nil, 0, false, "", "", true, store.KeyACL{}); err == nil {
		t.Fatal("unbound develop key accepted")
	}
	if _, _, err := e.iam.CreateKey(context.Background(), e.owner, "k", 0, nil, 0, true, "", id, true, store.KeyACL{}); err == nil {
		t.Fatal("view-only develop key accepted")
	}

	cs := connect(t, e.url(id), e.key(t, id, true))
	tools := mustTools(t, cs)
	if !slices.Contains(tools, "write_section") || !slices.Contains(tools, "invoke") {
		t.Fatalf("develop tools: %v", tools)
	}
	for _, n := range []string{"publish", "rollback", "delete_application", "create_instance", "exec"} {
		if slices.Contains(tools, n) {
			t.Fatalf("tool %s exposed: %v", n, tools)
		}
	}
	// The develop ceiling covers the draft only: release mutations and
	// deletion stay with console sessions even at the service layer.
	devKey, _, _ := e.iam.CreateKey(context.Background(), e.owner, "k", 0, nil, 0, false, "", id, true, store.KeyACL{})
	a := service.Actor{UserID: e.owner.UserID, WorkspaceID: e.owner.WorkspaceID, Kind: types.AuthAPIKey, KeyID: devKey.ID, KeyBoundID: id, KeyDevelop: true}
	v, err := e.apps.Get(context.Background(), a, id)
	if err != nil {
		t.Fatal(err)
	}
	if _, err := e.apps.Publish(context.Background(), a, id, v.Application.Version); err == nil || !strings.Contains(err.Error(), "console session") {
		t.Fatalf("publish by develop key: %v", err)
	}
	if err := e.apps.Delete(context.Background(), a, id, v.Application.Version); err == nil {
		t.Fatal("delete by develop key")
	}
	if _, err := e.apps.Get(context.Background(), a, other); err == nil {
		t.Fatal("develop key reached another application")
	}
}

func TestApplicationMCPDevelop(t *testing.T) {
	e := newAppEnv(t)
	id := e.app(t, "pricing")
	cs := connect(t, e.url(id), e.key(t, id, true))

	out, _ := call(t, cs, "application", map[string]any{})
	if !strings.Contains(out, `"pricing"`) || !strings.Contains(out, "- main") || !strings.Contains(out, "draft version 1") {
		t.Fatalf("outline: %s", out)
	}

	if out, isErr := call(t, cs, "write_section", map[string]any{"name": "rates", "code": "RATE = 3\ndef double(x):\n    return {\"v\": x[\"n\"] * 2}\n", "after": "^", "version": 1}); isErr || !strings.Contains(out, "draft version 2") {
		t.Fatalf("write rates: %s", out)
	}
	if out, isErr := call(t, cs, "write_section", map[string]any{"name": "main", "code": "def main(input):\n    return {\"total\": input.get(\"n\", 0) * RATE}\n", "version": 1}); !isErr || !strings.Contains(out, "version 2") {
		t.Fatalf("stale write accepted: %s", out)
	}
	if out, isErr := call(t, cs, "write_section", map[string]any{"name": "main", "code": "def main(input):\n    return {\"total\": input.get(\"n\", 0) * RATE}\n"}); isErr {
		t.Fatalf("write main: %s", out)
	}
	out, _ = call(t, cs, "application", map[string]any{})
	if !strings.Contains(out, "RATE ← rates") || strings.Index(out, "- rates") > strings.Index(out, "- main") {
		t.Fatalf("graph: %s", out)
	}
	if out, _ := call(t, cs, "read_section", map[string]any{"name": "rates"}); !strings.Contains(out, "RATE = 3") {
		t.Fatalf("read: %s", out)
	}

	if out, isErr := call(t, cs, "test", map[string]any{"input": map[string]any{"n": 4}}); isErr || !strings.Contains(out, `"total":12`) {
		t.Fatalf("test: %s", out)
	}
	if out, isErr := call(t, cs, "test", map[string]any{"input": map[string]any{"n": 5}, "entry": "double"}); isErr || !strings.Contains(out, `"v":10`) {
		t.Fatalf("debug entry: %s", out)
	}

	if out, isErr := call(t, cs, "save_test_case", map[string]any{"name": "four", "input": map[string]any{"n": 4}, "expected_output": map[string]any{"total": 12}}); isErr {
		t.Fatalf("save case: %s", out)
	}
	out, isErr := call(t, cs, "run_test_cases", map[string]any{})
	if isErr || !strings.Contains(out, "1/1 passed") {
		t.Fatalf("suite: %s", out)
	}
	out, _ = call(t, cs, "list_test_cases", map[string]any{})
	var listed struct {
		Cases []struct {
			ID string `json:"id"`
		} `json:"test_cases"`
		Latest *struct {
			Status string `json:"status"`
		} `json:"latest_run"`
	}
	if err := json.Unmarshal([]byte(out), &listed); err != nil || len(listed.Cases) != 1 || listed.Latest == nil {
		t.Fatalf("list: %s", out)
	}

	out, _ = call(t, cs, "check_release", map[string]any{})
	var rc application.ReleaseCheckResult
	if err := json.Unmarshal([]byte(out), &rc); err != nil || rc.Candidate == "" || rc.TestCaseCount != 1 {
		t.Fatalf("check_release: %s", out)
	}

	if out, isErr := call(t, cs, "update_settings", map[string]any{"name": "pricing v2", "input_schema": map[string]any{"type": "object", "required": []string{"n"}}}); isErr {
		t.Fatalf("settings: %s", out)
	}
	if out, _ := call(t, cs, "application", map[string]any{}); !strings.Contains(out, `"pricing v2"`) || !strings.Contains(out, `"required"`) {
		t.Fatalf("settings not saved: %s", out)
	}
	if _, isErr := call(t, cs, "delete_section", map[string]any{"name": "main"}); !isErr {
		t.Fatal("deleted main")
	}
	if out, isErr := call(t, cs, "delete_test_case", map[string]any{"id": listed.Cases[0].ID}); isErr {
		t.Fatalf("delete case: %s", out)
	}
	if out, isErr := call(t, cs, "delete_section", map[string]any{"name": "rates"}); isErr {
		t.Fatalf("delete rates: %s", out)
	}
	if out, _ := call(t, cs, "application", map[string]any{}); !strings.Contains(out, "missing_provider") {
		t.Fatalf("expected missing RATE diagnostic: %s", out)
	}
}

func TestApplicationMCPJSONPayloads(t *testing.T) {
	e := newAppEnv(t)
	id := e.app(t, "json payloads")
	cs := connect(t, e.url(id), e.key(t, id, true))
	const big = int64(9007199254740993)
	const bigText = "9007199254740993"

	code := `def main(input):
    return {"unexpected": True}

def echo(input):
    if input == None:
        return {"kind": "null"}
    return {"kind": "object", "n": input.get("n")}
`
	if out, isErr := call(t, cs, "write_section", map[string]any{"name": "main", "code": code}); isErr {
		t.Fatalf("write main: %s", out)
	}
	if out, isErr := call(t, cs, "test", map[string]any{"input": map[string]any{"n": big}, "entry": "echo"}); isErr || !strings.Contains(out, bigText) {
		t.Fatalf("large integer input rounded or run failed: %s", out)
	}
	if out, isErr := call(t, cs, "test", map[string]any{"input": nil, "entry": "echo"}); isErr || !strings.Contains(out, `"kind":"null"`) {
		t.Fatalf("explicit null input became an object or run failed: %s", out)
	}

	settings := map[string]any{
		"spec":         map[string]any{"capabilities": map[string]any{"io": map[string]any{"max_output_bytes": big}}},
		"input_schema": map[string]any{"type": "object", "properties": map[string]any{"id": map[string]any{"const": big}}},
	}
	if out, isErr := call(t, cs, "update_settings", settings); isErr {
		t.Fatalf("settings: %s", out)
	}
	v, err := e.apps.Get(context.Background(), e.owner, id)
	if err != nil {
		t.Fatal(err)
	}
	if !strings.Contains(string(v.Application.Spec), bigText) || !strings.Contains(string(v.Application.InputSchema), bigText) {
		t.Fatalf("large integers rounded in settings: spec=%s schema=%s", v.Application.Spec, v.Application.InputSchema)
	}

	save := map[string]any{
		"name":            "null assertion",
		"input":           map[string]any{},
		"expected_output": nil,
		"interrupts": []any{map[string]any{
			"expect_handler": "resume",
			"expect_context": map[string]any{"id": big},
			"event":          map[string]any{"id": big},
		}},
	}
	if out, isErr := call(t, cs, "save_test_case", save); isErr {
		t.Fatalf("save case: %s", out)
	}
	cases, _, err := e.apps.ListTestCases(context.Background(), e.owner, id)
	if err != nil || len(cases) != 1 {
		t.Fatalf("list cases: %v %v", cases, err)
	}
	tc := cases[0]
	if string(tc.ExpectedOutput) != "null" {
		t.Fatalf("explicit null expected output lost: %q", string(tc.ExpectedOutput))
	}
	if len(tc.Interrupts) != 1 || !strings.Contains(string(tc.Interrupts[0].ExpectContext), bigText) || !strings.Contains(string(tc.Interrupts[0].Event), bigText) {
		t.Fatalf("interrupt payload rounded: %+v", tc.Interrupts)
	}
	if out, isErr := call(t, cs, "run_test_cases", map[string]any{}); !isErr || !strings.Contains(out, "0/1 passed") {
		t.Fatalf("null output assertion did not run: %s", out)
	}
}

func TestApplicationMCPInvoke(t *testing.T) {
	e := newAppEnv(t)
	id := e.app(t, "invokable")
	cs := connect(t, e.url(id), e.key(t, id, false))
	tools := mustTools(t, cs)
	if !slices.Contains(tools, "invoke") || slices.Contains(tools, "write_section") {
		t.Fatalf("invoke tools: %v", tools)
	}
	out, isErr := call(t, cs, "invoke", map[string]any{"input": map[string]any{"name": "MCP"}})
	if !isErr || !strings.Contains(out, "not published") {
		t.Fatalf("invoke should reach the published-release path: %s", out)
	}
}

func TestWorkspaceApplicationDevTools(t *testing.T) {
	e := newAppEnv(t)
	a := service.Actor{
		UserID: e.owner.UserID, WorkspaceID: e.owner.WorkspaceID, Kind: types.AuthAPIKey,
		KeyACL: store.KeyACL{Applications: store.KeyApplicationACL{View: true, Invoke: true, Create: true, Edit: true}},
	}
	srv := newServer(nil, e.apps, nil, a, nil)
	ct, st := sdkmcp.NewInMemoryTransports()
	if _, err := srv.Connect(context.Background(), st, nil); err != nil {
		t.Fatal(err)
	}
	cs, err := sdkmcp.NewClient(&sdkmcp.Implementation{Name: "test"}, nil).Connect(context.Background(), ct, nil)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { cs.Close() })
	tools := mustTools(t, cs)
	for _, want := range []string{"list_applications", "create_application", "application", "write_application_section", "test_application", "invoke_application", "extensions"} {
		if want == "extensions" {
			continue
		}
		if !slices.Contains(tools, want) {
			t.Fatalf("missing %s: %v", want, tools)
		}
	}
	if slices.Contains(tools, "create_instance") {
		t.Fatalf("app-only ACL exposed instance tools: %v", tools)
	}
	res, err := cs.CallTool(context.Background(), &sdkmcp.CallToolParams{Name: "create_application", Arguments: map[string]any{
		"name": "workspace app", "spec": map[string]any{"capabilities": map[string]any{}},
		"input_schema": map[string]any{"type": "object"},
	}})
	if err != nil || res.IsError {
		t.Fatalf("create_application: %v %+v", err, res)
	}
	var out appSummary
	if err := json.Unmarshal([]byte(toolText(t, res)), &out); err != nil || out.ID == "" {
		t.Fatalf("create result: %s", toolText(t, res))
	}
	v, err := e.apps.Get(context.Background(), a, out.ID)
	if err != nil {
		t.Fatal(err)
	}
	if !strings.Contains(string(v.Application.Spec), "capabilities") || string(v.Application.InputSchema) == "" {
		t.Fatalf("spec/schema not stored: spec=%s schema=%s", v.Application.Spec, v.Application.InputSchema)
	}
}
