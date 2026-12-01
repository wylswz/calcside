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
		ApplicationHandler(apps, ac, strings.TrimPrefix(r.URL.Path, "/mcp/applications/")).ServeHTTP(w, r)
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
	_, secret, err := e.iam.CreateKey(context.Background(), e.owner, "k", 0, nil, 0, false, "", appID, develop)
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
	if code := postInitialize(t, e.url(id), e.key(t, id, false)); code != http.StatusForbidden {
		t.Fatalf("invoke-only key: %d", code)
	}
	if code := postInitialize(t, e.url(id), e.key(t, other, true)); code != http.StatusNotFound {
		t.Fatalf("develop key bound elsewhere: %d", code)
	}
	if code := postInitialize(t, e.url(id), "cs_bogus"); code != http.StatusUnauthorized {
		t.Fatalf("bad key: %d", code)
	}
	// develop needs an application binding and cannot mix with view_only.
	if _, _, err := e.iam.CreateKey(context.Background(), e.owner, "k", 0, nil, 0, false, "", "", true); err == nil {
		t.Fatal("unbound develop key accepted")
	}
	if _, _, err := e.iam.CreateKey(context.Background(), e.owner, "k", 0, nil, 0, true, "", id, true); err == nil {
		t.Fatal("view-only develop key accepted")
	}

	cs := connect(t, e.url(id), e.key(t, id, true))
	tools := mustTools(t, cs)
	for _, n := range []string{"publish", "rollback", "delete_application", "create_instance", "exec"} {
		if slices.Contains(tools, n) {
			t.Fatalf("tool %s exposed: %v", n, tools)
		}
	}
	// The develop ceiling covers the draft only: release mutations and
	// deletion stay with console sessions even at the service layer.
	devKey, _, _ := e.iam.CreateKey(context.Background(), e.owner, "k", 0, nil, 0, false, "", id, true)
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
