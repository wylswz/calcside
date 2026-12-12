package api

import (
	"context"
	"encoding/json"
	"fmt"
	"net/http"
	"net/http/httptest"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"calcside/cmd/calcside/internal/artifact"
	"calcside/cmd/calcside/internal/audit"
	"calcside/cmd/calcside/internal/auth"
	"calcside/cmd/calcside/internal/guardrails"
	"calcside/cmd/calcside/internal/service/access"
	adminsvc "calcside/cmd/calcside/internal/service/admin"
	appsvc "calcside/cmd/calcside/internal/service/application"
	auditsvc "calcside/cmd/calcside/internal/service/audit"
	"calcside/cmd/calcside/internal/service/catalog"
	"calcside/cmd/calcside/internal/service/iam"
	llmprovidersvc "calcside/cmd/calcside/internal/service/llmprovider"
	policysvc "calcside/cmd/calcside/internal/service/policy"
	runsvc "calcside/cmd/calcside/internal/service/run"
	"calcside/cmd/calcside/internal/service/sandbox"
	"calcside/cmd/calcside/internal/service/vault"
	workspacesvc "calcside/cmd/calcside/internal/service/workspace"
	"calcside/internal/capability"
	capfs "calcside/internal/capability/fs"
	capio "calcside/internal/capability/io"
	"calcside/internal/engine"
	"calcside/internal/runtime"
	"calcside/internal/runtime/instance"
	"calcside/internal/store"
	"calcside/internal/store/storetest"
	"calcside/internal/types"
)

func loginAdmin(e *env, username string) (*store.User, []*http.Cookie) {
	e.t.Helper()
	u, err := e.st.BootstrapAdminUser(context.Background(), username, username+"@basic.localhost", "$2a$10$abcdefghijklmnopqrstuv")
	if err != nil {
		e.t.Fatal(err)
	}
	svc := auth.NewService(e.st, false)
	defer svc.Close()
	raw, err := svc.CreateSession(context.Background(), u.ID)
	if err != nil {
		e.t.Fatal(err)
	}
	return u, []*http.Cookie{{Name: auth.SessionCookie, Value: raw}}
}

func TestAdminSuspensionFencesSessionsKeysInstancesAndReplicas(t *testing.T) {
	e := newEnv(t)
	csrf := map[string]string{"X-Requested-With": "calcside"}
	_, adminCookies := loginAdmin(e, "ops-admin")
	victimCookies := login(e, "victim@example.com")
	victim, _ := e.st.GetUserByEmail(context.Background(), "victim@example.com")

	// Non-admin cannot access admin endpoints.
	code, _, _ := e.req("GET", "/api/v1/admin/users/"+victim.ID, "", nil, victimCookies)
	if code != http.StatusForbidden {
		t.Fatalf("non-admin inspect: status=%d, want 403", code)
	}

	// Victim creates an API key, an instance, and a team workspace with a persistent instance.
	code, km, _ := e.req("POST", "/api/v1/keys", `{"name":"vk"}`, csrf, victimCookies)
	if code != 201 {
		t.Fatalf("create key: %d %v", code, km)
	}
	victimBearer := map[string]string{"Authorization": "Bearer " + km["secret"].(string)}

	code, im, _ := e.req("POST", "/api/v1/instances", `{"capabilities":{"fs":{}}}`, csrf, victimCookies)
	if code != 201 {
		t.Fatalf("create instance: %d %v", code, im)
	}
	instID := im["instance"].(map[string]any)["id"].(string)

	code, wm, _ := e.req("POST", "/api/v1/workspaces", `{"name":"team-susp"}`, csrf, victimCookies)
	if code != 201 {
		t.Fatalf("create workspace: %d %v", code, wm)
	}
	teamWS := wm["workspace"].(map[string]any)["id"].(string)
	now := time.Now().UTC()
	rel, err := store.NewServingRelease(teamWS, victim.ID, json.RawMessage(`{}`), runtime.PolicyBundle{}, runtime.ProgramBundle{
		Sources:      map[string][]byte{"main.star": []byte("def main(x):\n  return x\n")},
		InputSchema:  json.RawMessage(`{"type":"object"}`),
		OutputSchema: json.RawMessage(`{"type":"object"}`),
	}, now)
	if err != nil {
		t.Fatal(err)
	}
	if err := e.st.CreateServingRelease(context.Background(), rel); err != nil {
		t.Fatal(err)
	}
	pin := &store.PersistentInstance{
		ID: store.NewID(store.PrefixPersistentInstance), WorkspaceID: teamWS, UserID: victim.ID,
		ReleaseID: rel.ID, Labels: map[string]string{}, Enabled: true, Generation: 1,
		CreatedAt: now, UpdatedAt: now,
	}
	if err := e.st.CreatePersistentInstance(context.Background(), pin); err != nil {
		t.Fatal(err)
	}

	// Admin inspection returns redacted view (never password hash).
	code, insp, _ := e.req("GET", "/api/v1/admin/users/"+victim.ID, "", nil, adminCookies)
	if code != 200 || insp["live_instances"].(float64) != 1 {
		t.Fatalf("admin inspect user: %d %v", code, insp)
	}
	if _, hasHash := insp["password_hash"]; hasHash {
		t.Fatal("admin inspect leaked password_hash")
	}

	// Admin suspends team workspace -> persistent instance is disabled & workspace requests rejected.
	code, sres, _ := e.req("POST", "/api/v1/admin/workspaces/"+teamWS+"/suspend", `{"reason":"abuse"}`, csrf, adminCookies)
	if code != 200 || sres["persistent_disabled"].(float64) != 1 {
		t.Fatalf("suspend workspace: %d %v", code, sres)
	}
	gotPin, err := e.st.GetPersistentInstance(context.Background(), teamWS, pin.ID)
	if err != nil || gotPin.Enabled || gotPin.Generation != 2 {
		t.Fatalf("persistent instance not fenced on workspace suspend: %+v err=%v", gotPin, err)
	}
	code, _, _ = e.req("POST", "/api/v1/instances?workspace="+teamWS, `{"capabilities":{"fs":{}}}`, csrf, victimCookies)
	if code != http.StatusForbidden {
		t.Fatalf("suspended workspace create: status=%d, want 403", code)
	}

	// Admin suspends victim user -> existing session & key stop working immediately, live instance terminated.
	code, ures, _ := e.req("POST", "/api/v1/admin/users/"+victim.ID+"/suspend", `{"reason":"tos violation"}`, csrf, adminCookies)
	if code != 200 || ures["instances_terminated"].(float64) != 1 || ures["keys_revoked"].(float64) < 1 {
		t.Fatalf("suspend user: %d %v", code, ures)
	}
	gotInst, err := e.st.GetInstance(context.Background(), store.PersonalWorkspaceID(victim.ID), instID)
	if err != nil || gotInst.Status != types.InstanceDeleted {
		t.Fatalf("victim instance not terminated: %+v err=%v", gotInst, err)
	}
	code, _, _ = e.req("GET", "/api/v1/instances", "", nil, victimCookies)
	if code != http.StatusUnauthorized && code != http.StatusForbidden {
		t.Fatalf("suspended session still worked: %d", code)
	}
	code, _, _ = e.req("GET", "/api/v1/instances", "", victimBearer, nil)
	if code != http.StatusUnauthorized && code != http.StatusForbidden {
		t.Fatalf("suspended API key still worked: %d", code)
	}

	// Admin restores user and workspace.
	code, _, _ = e.req("POST", "/api/v1/admin/users/"+victim.ID+"/restore", "", csrf, adminCookies)
	if code != 200 {
		t.Fatalf("restore user: %d", code)
	}
	code, _, _ = e.req("POST", "/api/v1/admin/workspaces/"+teamWS+"/restore", "", csrf, adminCookies)
	if code != 200 {
		t.Fatalf("restore workspace: %d", code)
	}
}

func TestAtomicGlobalQuotaAcrossWorkspacesAndEntityCaps(t *testing.T) {
	st, err := store.Open(context.Background(), "sqlite", storetest.SQLite(t))
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { st.Close() })
	reg := capability.NewRegistry()
	reg.Register(capfs.Factory())
	reg.Register(capio.Factory())
	limits := capability.ServerLimits{DefaultTTL: 15 * time.Minute, MaxTTL: 24 * time.Hour, MaxExecTimeout: 5 * time.Minute, MaxFSQuotaBytes: 64 << 20}
	mgr := instance.New(instance.Options{
		Engine: engine.New(8), Registry: reg, Limits: limits,
		EvalTimeout: time.Second, ReapInterval: time.Hour,
	})
	t.Cleanup(mgr.StopReaper)
	ac := access.New(st)
	rec := audit.NewRecorder(st)
	t.Cleanup(rec.Close)
	vaultSvc := vault.New(st, nil, ac)
	sbx := sandbox.New(sandbox.Options{
		Store: st, Runtime: mgr, Secrets: vaultSvc, Audit: rec, Registry: reg, Limits: limits,
		Access: ac, MaxInstancesPerUser: 2, // global across all workspaces!
	})
	appSvc, err := appsvc.New(appsvc.Options{Store: st, Runtime: mgr, Sandbox: sbx, Access: ac, Audit: rec, MaxPerUser: 2})
	if err != nil {
		t.Fatal(err)
	}
	wsSvc := workspacesvc.New(st, ac)
	wsSvc.SetMaxWorkspacesPerUser(2)
	polSvc := policysvc.New(st, ac)
	polSvc.SetMaxPoliciesPerWorkspace(2)
	iamSvc := iam.New(st, ac, sbx, 2, nil)
	iamSvc.SetMaxKeysPerWorkspace(2)

	authSvc := auth.NewService(st, false)
	t.Cleanup(authSvc.Close)
	previews, _ := NewArtifactPreviews(artifact.Config{}, sbx, nil)
	t.Cleanup(previews.Close)
	runSvc, _ := runsvc.New(runsvc.Options{Store: st, Runtime: mgr, Sandbox: sbx, Access: ac, Audit: rec})
	srv := httptest.NewServer(Handler(Deps{
		IAM: iamSvc, Vault: vaultSvc, Application: appSvc,
		Module: mustModule(st, ac, reg, sbx), Policy: polSvc,
		LLMProvider: llmprovidersvc.New(st, ac, mustExtRepo(t, st)),
		Audit:       auditsvc.New(st, ac), Catalog: catalog.New(reg, nil),
		Sandbox: sbx, Access: ac, Workspace: wsSvc, Admin: adminsvc.New(st, mgr),
		Auth: authSvc, Previews: previews, Run: runSvc,
	}))
	t.Cleanup(srv.Close)

	e := &env{t: t, st: st, srv: srv, sbx: sbx, rec: rec}
	csrf := map[string]string{"X-Requested-With": "calcside"}
	cookies := login(e, "quota@example.com")

	// Workspace count cap: 2 allowed, 3rd rejected with 429.
	code, w1, _ := e.req("POST", "/api/v1/workspaces", `{"name":"w1"}`, csrf, cookies)
	if code != 201 {
		t.Fatalf("ws1: %d", code)
	}
	ws1 := w1["workspace"].(map[string]any)["id"].(string)
	code, w2, _ := e.req("POST", "/api/v1/workspaces", `{"name":"w2"}`, csrf, cookies)
	if code != 201 {
		t.Fatalf("ws2: %d", code)
	}
	ws2 := w2["workspace"].(map[string]any)["id"].(string)
	code, _, _ = e.req("POST", "/api/v1/workspaces", `{"name":"w3"}`, csrf, cookies)
	if code != http.StatusTooManyRequests {
		t.Fatalf("ws3 cap: status=%d, want 429", code)
	}

	// Concurrent instance creates across personal + ws1 + ws2 with global cap = 2:
	// strictly 2 must succeed, the remaining 4 must receive 429.
	var created, limited atomic.Int32
	var wg sync.WaitGroup
	paths := []string{
		"/api/v1/instances",
		"/api/v1/instances?workspace=" + ws1,
		"/api/v1/instances?workspace=" + ws2,
		"/api/v1/instances",
		"/api/v1/instances?workspace=" + ws1,
		"/api/v1/instances?workspace=" + ws2,
	}
	for _, p := range paths {
		wg.Add(1)
		go func(target string) {
			defer wg.Done()
			c, _, _ := e.req("POST", target, `{"capabilities":{"fs":{}}}`, csrf, cookies)
			switch c {
			case http.StatusCreated:
				created.Add(1)
			case http.StatusTooManyRequests:
				limited.Add(1)
			default:
				t.Errorf("unexpected status %d on %s", c, target)
			}
		}(p)
	}
	wg.Wait()
	if created.Load() != 2 || limited.Load() != 4 {
		t.Fatalf("concurrent global instance quota: created=%d limited=%d, want 2/4", created.Load(), limited.Load())
	}

	// Entity count caps: policies & keys in ws1 capped at 2.
	for i := 0; i < 3; i++ {
		c, _, _ := e.req("POST", "/api/v1/policies?workspace="+ws1, fmt.Sprintf(`{"name":"p%d","rego":"package calcside.hooks"}`, i), csrf, cookies)
		want := http.StatusCreated
		if i == 2 {
			want = http.StatusTooManyRequests
		}
		if c != want {
			t.Fatalf("policy %d: status=%d, want %d", i, c, want)
		}
	}
	for i := 0; i < 3; i++ {
		c, _, _ := e.req("POST", "/api/v1/keys?workspace="+ws1, fmt.Sprintf(`{"name":"k%d"}`, i), csrf, cookies)
		want := http.StatusCreated
		if i == 2 {
			want = http.StatusTooManyRequests
		}
		if c != want {
			t.Fatalf("key %d: status=%d, want %d", i, c, want)
		}
	}
}

func TestRateLimitingIsolatesTenantsAndPreservesKeyNonEnumeration(t *testing.T) {
	st, err := store.Open(context.Background(), "sqlite", storetest.SQLite(t))
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { st.Close() })
	reg := capability.NewRegistry()
	reg.Register(capfs.Factory())
	reg.Register(capio.Factory())
	limits := capability.ServerLimits{DefaultTTL: 15 * time.Minute, MaxTTL: 24 * time.Hour, MaxExecTimeout: 5 * time.Minute}
	mgr := instance.New(instance.Options{
		Engine: engine.New(8), Registry: reg, Limits: limits,
		EvalTimeout: time.Second, ReapInterval: time.Hour,
	})
	t.Cleanup(mgr.StopReaper)
	ac := access.New(st)
	rec := audit.NewRecorder(st)
	t.Cleanup(rec.Close)
	sbx := sandbox.New(sandbox.Options{Store: st, Runtime: mgr, Audit: rec, Registry: reg, Limits: limits, Access: ac})
	appSvc, _ := appsvc.New(appsvc.Options{Store: st, Runtime: mgr, Sandbox: sbx, Access: ac, Audit: rec})
	authSvc := auth.NewService(st, false)
	t.Cleanup(authSvc.Close)
	previews, _ := NewArtifactPreviews(artifact.Config{}, sbx, nil)
	t.Cleanup(previews.Close)
	runSvc, _ := runsvc.New(runsvc.Options{Store: st, Runtime: mgr, Sandbox: sbx, Access: ac, Audit: rec})

	rl := &RateLimitSet{
		PolicyValidate: guardrails.NewRateLimiter(2, time.Minute),
		InstanceCreate: guardrails.NewRateLimiter(2, time.Minute),
		Execution:      guardrails.NewRateLimiter(2, time.Minute),
		MCP:            guardrails.NewRateLimiter(2, time.Minute),
	}
	h := Handler(Deps{
		IAM: iam.New(st, ac, sbx, 10, nil), Vault: vault.New(st, nil, ac),
		Application: appSvc, Module: mustModule(st, ac, reg, sbx),
		Policy: policysvc.New(st, ac), LLMProvider: llmprovidersvc.New(st, ac, mustExtRepo(t, st)),
		Audit: auditsvc.New(st, ac), Catalog: catalog.New(reg, nil),
		Sandbox: sbx, Access: ac, Workspace: workspacesvc.New(st, ac),
		Admin: adminsvc.New(st, mgr), Auth: authSvc, Previews: previews, Run: runSvc,
		RateLimits: rl,
	})

	uA, _ := st.UpsertUserByEmail(context.Background(), "rl-a@example.com", "A", "")
	uB, _ := st.UpsertUserByEmail(context.Background(), "rl-b@example.com", "B", "")
	sessA, _ := authSvc.CreateSession(context.Background(), uA.ID)
	sessB, _ := authSvc.CreateSession(context.Background(), uB.ID)

	doValidate := func(remoteAddr, cookie, bearer string) int {
		req := httptest.NewRequest(http.MethodPost, "/api/v1/policies/validate", strings.NewReader(`{"rego":"package calcside.hooks"}`))
		req.RemoteAddr = remoteAddr
		req.Header.Set("Content-Type", "application/json")
		req.Header.Set("X-Requested-With", "calcside")
		if cookie != "" {
			req.AddCookie(&http.Cookie{Name: auth.SessionCookie, Value: cookie})
		}
		if bearer != "" {
			req.Header.Set("Authorization", "Bearer "+bearer)
		}
		w := httptest.NewRecorder()
		h.ServeHTTP(w, req)
		return w.Code
	}

	// Tenant A exhausts its limit from IP 198.51.100.1.
	if got := doValidate("198.51.100.1:1001", sessA, ""); got != 200 {
		t.Fatalf("A #1: %d", got)
	}
	if got := doValidate("198.51.100.1:1002", sessA, ""); got != 200 {
		t.Fatalf("A #2: %d", got)
	}
	if got := doValidate("198.51.100.1:1003", sessA, ""); got != http.StatusTooManyRequests {
		t.Fatalf("A #3 should be 429, got %d", got)
	}
	// Tenant B from IP 203.0.113.2 is unaffected!
	if got := doValidate("203.0.113.2:2001", sessB, ""); got != 200 {
		t.Fatalf("B unaffected: got %d, want 200", got)
	}
	// Invalid API key returns standard 401 without revealing existence.
	if got := doValidate("203.0.113.99:3001", "", "cs_nonexistentkeyvalue123456789012"); got != http.StatusUnauthorized {
		t.Fatalf("invalid key: got %d, want 401", got)
	}
}
