package main

import (
	"context"
	"encoding/json"
	"fmt"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"calcside/cmd/calcside/internal/auth"
	"calcside/cmd/calcside/internal/config"
	"calcside/internal/cloud"
	"calcside/internal/node"
	"calcside/internal/nodeagent"
	"calcside/internal/runtime"
	"calcside/internal/runtime/remote"
	"calcside/internal/runtime/subproc"
	"calcside/internal/store"
	"calcside/internal/store/storetest"
	"calcside/internal/types"
)

func TestMain(m *testing.M) {
	if len(os.Args) == 2 && os.Args[1] == subproc.ChildArg {
		if err := subproc.RunChild(os.Stdin, os.Stdout, nil); err != nil {
			fmt.Fprintln(os.Stderr, err)
			os.Exit(1)
		}
		os.Exit(0)
	}
	os.Exit(m.Run())
}

func testConfig(t *testing.T) config.Config {
	t.Helper()
	return config.Config{
		Addr: "127.0.0.1:0", AddrExplicit: true, Dev: true, ConsoleOrigin: "http://localhost:8080",
		Store: types.DriverSQLite, DSN: storetest.SQLite(t),
		WorkerKey:  "test-worker-key",
		DefaultTTL: time.Minute, MaxTTL: time.Hour, MaxExecTimeout: time.Minute,
		MaxConcurrentExecs: 2, ReaperInterval: time.Hour, PolicyEvalTimeout: time.Second,
		ExtCacheDir: t.TempDir(),
	}
}

func request(t *testing.T, h http.Handler, method, path, body string, want int) map[string]any {
	t.Helper()
	r := httptest.NewRequest(method, path, strings.NewReader(body))
	r.Header.Set("Content-Type", "application/json")
	r.Header.Set("X-Requested-With", "calcside")
	w := httptest.NewRecorder()
	h.ServeHTTP(w, r)
	if w.Code != want {
		t.Fatalf("%s %s: status=%d body=%s", method, path, w.Code, w.Body.String())
	}
	var out map[string]any
	if err := json.Unmarshal(w.Body.Bytes(), &out); err != nil {
		t.Fatal(err)
	}
	return out
}

// registerWorker announces a worker boot through the signed internal
// callback surface — the only way nodes join the scheduler now that
// static worker lists are gone.
func registerWorker(t *testing.T, h http.Handler, key, nodeID, addr string) {
	t.Helper()
	body := fmt.Sprintf(`{"node_id":%q,"boot_id":"boot1","capacity":8,"addr":%q}`, nodeID, addr)
	req := httptest.NewRequest("POST", "/internal/v1/nodes/register", strings.NewReader(body))
	req.Header.Set("Content-Type", "application/json")
	remote.SignRequest([]byte(key), nodeID, req, []byte(body), time.Now())
	w := httptest.NewRecorder()
	h.ServeHTTP(w, req)
	if w.Code != http.StatusOK {
		t.Fatalf("register worker %s: %d %s", nodeID, w.Code, w.Body.String())
	}
}

func TestInitializeApp(t *testing.T) {
	{
		t.Run("remote", func(t *testing.T) {
			cfg := testConfig(t)
			nd := node.Build(node.Config{Limits: cfg.ExecLimits()})
			t.Cleanup(nd.Close)
			worker := httptest.NewServer(remote.NewHandler(nd.Manager, []byte("test-worker-key")))
			t.Cleanup(worker.Close)
			app, cleanup, err := initializeApp(t.Context(), cfg)
			if err != nil {
				t.Fatal(err)
			}
			t.Cleanup(cleanup)
			if app.Server.Addr != cfg.Addr || app.Sandbox == nil {
				t.Fatalf("incomplete app: %+v", app)
			}
			h := app.Server.Handler
			registerWorker(t, app.Internal.Handler, cfg.WorkerKey, "worker-test", strings.TrimPrefix(worker.URL, "http://"))
			request(t, h, "GET", "/healthz", "", http.StatusOK)
			if got := request(t, h, "GET", "/api/v1/auth/config", "", http.StatusOK); got["dev_mode"] != true || got["google"] != false {
				t.Fatalf("auth config: %v", got)
			}
			created := request(t, h, "POST", "/api/v1/instances", `{"capabilities":{}}`, http.StatusCreated)
			id := created["instance"].(map[string]any)["id"].(string)
			lst := request(t, h, "GET", "/api/v1/instances", "", http.StatusOK)
			if _, ok := lst["instances"]; !ok {
				t.Fatalf("instances list: %v", lst)
			}
			wss := request(t, h, "GET", "/api/v1/workspaces", "", http.StatusOK)
			if _, ok := wss["workspaces"]; !ok {
				t.Fatalf("workspaces list: %v", wss)
			}
			out := request(t, h, "POST", "/api/v1/instances/"+id+"/exec", `{"code":"x = 41\nprint(x + 1)"}`, http.StatusOK)
			if out["output"] != "42\n" {
				t.Fatalf("exec: %v", out)
			}
			out = request(t, h, "POST", "/api/v1/instances/"+id+"/exec", `{"code":"print(x)"}`, http.StatusOK)
			if out["output"] != "41\n" {
				t.Fatalf("globals not preserved: %v", out)
			}
			// Client-facing listener must NEVER expose /internal/v1/* by default.
			r := httptest.NewRequest("GET", remote.ExtTreePath, nil)
			w := httptest.NewRecorder()
			h.ServeHTTP(w, r)
			if w.Code != http.StatusNotFound {
				t.Fatalf("client-facing extension callback: want 404, got %d", w.Code)
			}
			// Internal listener serves /internal/v1/* and requires HMAC auth.
			wInt := httptest.NewRecorder()
			app.Internal.Handler.ServeHTTP(wInt, httptest.NewRequest("GET", remote.ExtTreePath, nil))
			if wInt.Code != http.StatusUnauthorized {
				t.Fatalf("internal unsigned extension callback: want 401, got %d", wInt.Code)
			}
		})
	}
}

type trackedStore struct {
	store.Store
	closes       int
	adminUpserts int
}

func (s *trackedStore) BootstrapAdminUser(ctx context.Context, username, email, passwordHash string) (*store.User, error) {
	s.adminUpserts++
	return s.Store.BootstrapAdminUser(ctx, username, email, passwordHash)
}

func (s *trackedStore) Close() error {
	s.closes++
	return s.Store.Close()
}

func trackStore(t *testing.T, cfg *config.Config) *trackedStore {
	t.Helper()
	st, err := store.Open(t.Context(), cfg.Store, cfg.DSN)
	if err != nil {
		t.Fatal(err)
	}
	tracked := &trackedStore{Store: st}
	t.Cleanup(func() { _ = st.Close() })
	cfg.Store = types.StoreDriver(t.Name())
	store.RegisterDriver(cfg.Store, func(context.Context, string) (store.Store, error) { return tracked, nil })
	return tracked
}

func TestInitializeAppFailureCleanup(t *testing.T) {
	for _, tc := range []struct {
		name   string
		mutate func(*config.Config)
		want   string
	}{
		{"basic-auth", func(c *config.Config) { c.AdminUsername = "admin" }, "--admin-username"},
		{"cipher", func(c *config.Config) { c.SecretKey = "invalid" }, "--secret-key:"},
		{"policy", func(c *config.Config) { c.PolicyDir = filepath.Join(t.TempDir(), "[") }, "--policy-dir:"},
		{"worker-key", func(c *config.Config) { c.WorkerKey = "" }, "--worker-key is required"},
		{"dev-address", func(c *config.Config) { c.Addr = "0.0.0.0:8080" }, "dev mode refuses non-loopback"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			cfg := testConfig(t)
			st := trackStore(t, &cfg)
			tc.mutate(&cfg)
			app, cleanup, err := initializeApp(t.Context(), cfg)
			if cleanup != nil {
				t.Cleanup(cleanup)
			}
			if err == nil || !strings.Contains(err.Error(), tc.want) || app != nil || cleanup != nil {
				t.Fatalf("app=%v cleanup=%t err=%v", app, cleanup != nil, err)
			}
			if st.closes != 1 {
				t.Fatalf("store closed %d times, want once", st.closes)
			}
		})
	}
}

func TestInitializeAppProduction(t *testing.T) {
	cfg := testConfig(t)
	cfg.Dev = false
	st := trackStore(t, &cfg)
	app, cleanup, err := initializeApp(t.Context(), cfg)
	if err != nil {
		t.Fatal(err)
	}
	defer func() {
		cleanup()
		if st.closes != 1 {
			t.Errorf("store closed %d times, want once", st.closes)
		}
	}()
	request(t, app.Server.Handler, "GET", "/api/v1/me", "", http.StatusUnauthorized)
}

func TestInitializeAppFlushesAuditBeforeClosingStore(t *testing.T) {
	cfg := testConfig(t)
	// real worker fixture — instance create/exec must hit a live runtime
	nd := node.Build(node.Config{Limits: cfg.ExecLimits()})
	t.Cleanup(nd.Close)
	worker := httptest.NewServer(remote.NewHandler(nd.Manager, []byte(cfg.WorkerKey)))
	t.Cleanup(worker.Close)
	st := trackStore(t, &cfg)
	var id string
	func() {
		app, cleanup, err := initializeApp(t.Context(), cfg)
		if err != nil {
			t.Fatal(err)
		}
		defer cleanup()
		h := app.Server.Handler
		registerWorker(t, app.Internal.Handler, cfg.WorkerKey, "worker-test", strings.TrimPrefix(worker.URL, "http://"))
		created := request(t, h, "POST", "/api/v1/instances", `{"capabilities":{}}`, http.StatusCreated)
		id = created["instance"].(map[string]any)["id"].(string)
		request(t, h, "POST", "/api/v1/instances/"+id+"/exec", `{"code":"io.println(42)"}`, http.StatusOK)
	}()
	if st.closes != 1 {
		t.Fatalf("store closed %d times, want once", st.closes)
	}
	reopened, err := store.Open(t.Context(), types.DriverSQLite, cfg.DSN)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = reopened.Close() })
	events, err := reopened.ListAuditEvents(t.Context(), store.AuditFilter{InstanceID: id})
	if err != nil || len(events) == 0 {
		t.Fatalf("audit was not flushed: events=%v err=%v", events, err)
	}
}

func TestInitializeAppDoesNotMigrate(t *testing.T) {
	cfg := testConfig(t)
	cfg.DSN = filepath.Join(t.TempDir(), "unmigrated.db")
	st := trackStore(t, &cfg)
	app, cleanup, err := initializeApp(t.Context(), cfg)
	if cleanup != nil {
		t.Cleanup(cleanup)
	}
	if err == nil || !strings.Contains(err.Error(), "users") || app != nil || cleanup != nil {
		t.Fatalf("app=%v cleanup=%t err=%v", app, cleanup != nil, err)
	}
	if st.closes != 1 {
		t.Fatalf("store closed %d times, want once", st.closes)
	}
}

func TestServerAddr(t *testing.T) {
	for _, tc := range []struct {
		cfg  config.Config
		want string
	}{
		{config.Config{Addr: ":8080"}, ":8080"},
		{config.Config{Addr: ":8080", Dev: true}, "127.0.0.1:8080"},
		{config.Config{Addr: "127.0.0.1:8787", Dev: true, AddrExplicit: true}, "127.0.0.1:8787"},
	} {
		if got := serverAddr(tc.cfg); got != tc.want {
			t.Errorf("serverAddr(%+v) = %q, want %q", tc.cfg, got, tc.want)
		}
	}
}

func TestBasicLogin(t *testing.T) {
	cfg := testConfig(t)
	cfg.Dev = false
	cfg.AdminUsername = "admin"
	cfg.AdminPassword = "test-password:with-colon"
	st := trackStore(t, &cfg)
	app, cleanup, err := initializeApp(t.Context(), cfg)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(cleanup)
	h := app.Server.Handler
	if got := request(t, h, "GET", "/api/v1/auth/config", "", http.StatusOK); got["basic"] != true || got["google"] != false || got["dev_mode"] != false {
		t.Fatalf("auth config: %v", got)
	}
	request(t, h, "GET", "/api/v1/me", "", http.StatusUnauthorized)
	r := httptest.NewRequest("GET", "/api/v1/auth/config", nil)
	r.AddCookie(&http.Cookie{Name: auth.SessionCookie, Value: "stale-session"})
	w := httptest.NewRecorder()
	h.ServeHTTP(w, r)
	if w.Code != http.StatusOK {
		t.Fatalf("stale session blocked login configuration: %d", w.Code)
	}
	var cookies []*http.Cookie
	for _, tc := range []struct {
		name, username, password string
		csrf                     bool
		want                     int
	}{
		{"csrf", "admin", cfg.AdminPassword, false, http.StatusForbidden},
		{"wrong-user", "other", cfg.AdminPassword, true, http.StatusUnauthorized},
		{"wrong-password", "admin", "wrong", true, http.StatusUnauthorized},
		{"empty", "", "", true, http.StatusUnauthorized},
		{"success", "admin", cfg.AdminPassword, true, http.StatusOK},
	} {
		t.Run(tc.name, func(t *testing.T) {
			r := httptest.NewRequest("POST", "/auth/basic/login", nil)
			r.SetBasicAuth(tc.username, tc.password)
			r.AddCookie(&http.Cookie{Name: auth.SessionCookie, Value: "stale-session"})
			if tc.csrf {
				r.Header.Set("X-Requested-With", "calcside")
			}
			w := httptest.NewRecorder()
			h.ServeHTTP(w, r)
			if w.Code != tc.want {
				t.Fatalf("status=%d body=%s", w.Code, w.Body.String())
			}
			if tc.want == http.StatusOK {
				cookies = w.Result().Cookies()
			} else if len(w.Result().Cookies()) != 0 || st.adminUpserts != 0 {
				t.Fatal("failed login issued a cookie or provisioned an administrator")
			}
		})
	}
	if len(cookies) != 1 || cookies[0].Name != auth.SessionCookie || !cookies[0].HttpOnly || cookies[0].SameSite != http.SameSiteLaxMode || cookies[0].Path != "/" {
		t.Fatal("missing or unsafe session cookie")
	}
	call := func(method, path, body string, csrf bool, want int) map[string]any {
		t.Helper()
		r := httptest.NewRequest(method, path, strings.NewReader(body))
		r.Header.Set("Content-Type", "application/json")
		if csrf {
			r.Header.Set("X-Requested-With", "calcside")
		}
		for _, cookie := range cookies {
			r.AddCookie(cookie)
		}
		w := httptest.NewRecorder()
		h.ServeHTTP(w, r)
		if w.Code != want {
			t.Fatalf("%s %s: status=%d body=%s", method, path, w.Code, w.Body.String())
		}
		var out map[string]any
		if err := json.Unmarshal(w.Body.Bytes(), &out); err != nil {
			t.Fatal(err)
		}
		return out
	}
	me := call("GET", "/api/v1/me", "", false, http.StatusOK)
	if me["kind"] != "session" || me["user"].(map[string]any)["name"] != "admin" || me["user"].(map[string]any)["is_admin"] != true {
		t.Fatalf("not a Basic Auth session: %v", me)
	}
	persisted, err := st.GetUser(t.Context(), me["user"].(map[string]any)["id"].(string))
	if err != nil || !persisted.IsAdmin || st.adminUpserts != 1 {
		t.Fatalf("administrator not persisted on first login: %v", err)
	}
	call("POST", "/api/v1/keys", `{"name":"basic-key"}`, false, http.StatusForbidden)
	call("POST", "/api/v1/keys", `{"name":"basic-key"}`, true, http.StatusCreated)
	call("POST", "/auth/logout", "", true, http.StatusOK)
	call("GET", "/api/v1/me", "", false, http.StatusUnauthorized)
	r = httptest.NewRequest("GET", "/api/v1/me", nil)
	r.SetBasicAuth(cfg.AdminUsername, cfg.AdminPassword)
	w = httptest.NewRecorder()
	h.ServeHTTP(w, r)
	if w.Code != http.StatusUnauthorized {
		t.Fatal("Basic credentials must not authenticate API requests directly")
	}
	r = httptest.NewRequest("POST", "/auth/basic/login", nil)
	r.SetBasicAuth(cfg.AdminUsername, cfg.AdminPassword)
	r.Header.Set("X-Requested-With", "calcside")
	w = httptest.NewRecorder()
	h.ServeHTTP(w, r)
	if w.Code != http.StatusOK {
		t.Fatalf("repeat login: %d %s", w.Code, w.Body.String())
	}
	cookies = w.Result().Cookies()
	again := call("GET", "/api/v1/me", "", false, http.StatusOK)
	if again["user"].(map[string]any)["id"] != me["user"].(map[string]any)["id"] || again["user"].(map[string]any)["is_admin"] != true {
		t.Fatal("repeat login changed user identity")
	}
	keys := call("GET", "/api/v1/keys", "", false, http.StatusOK)
	if len(keys["keys"].([]any)) != 1 {
		t.Fatal("repeat login lost access to API keys")
	}
}

func TestBasicLoginDisabled(t *testing.T) {
	cfg := testConfig(t)
	cfg.Dev = false
	app, cleanup, err := initializeApp(t.Context(), cfg)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(cleanup)
	if got := request(t, app.Server.Handler, "GET", "/api/v1/auth/config", "", http.StatusOK); got["basic"] != false {
		t.Fatalf("auth config: %v", got)
	}
	request(t, app.Server.Handler, "POST", "/auth/basic/login", "", http.StatusNotFound)
}

func TestConfiguredAdminUpgradesExistingUser(t *testing.T) {
	cfg := testConfig(t)
	cfg.Dev = false
	cfg.AdminUsername, cfg.AdminPassword = "admin", "test-password"
	st := trackStore(t, &cfg)
	legacy, err := st.UpsertUserByEmail(t.Context(), "admin@basic.localhost", "admin", "")
	if err != nil || legacy.IsAdmin {
		t.Fatalf("create legacy user: %v", err)
	}
	app, cleanup, err := initializeApp(t.Context(), cfg)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(cleanup)
	if st.adminUpserts != 0 {
		t.Fatal("administrator provisioned before first login")
	}
	for _, password := range []string{"wrong", cfg.AdminPassword} {
		r := httptest.NewRequest("POST", "/auth/basic/login", nil)
		r.SetBasicAuth(cfg.AdminUsername, password)
		r.Header.Set("X-Requested-With", "calcside")
		w := httptest.NewRecorder()
		app.Server.Handler.ServeHTTP(w, r)
		wantAdmin, wantStatus := password == cfg.AdminPassword, http.StatusUnauthorized
		if wantAdmin {
			wantStatus = http.StatusOK
		}
		if w.Code != wantStatus {
			t.Fatalf("login: %d %s", w.Code, w.Body.String())
		}
		got, err := st.GetUser(t.Context(), legacy.ID)
		if err != nil || got.IsAdmin != wantAdmin || !got.CreatedAt.Equal(legacy.CreatedAt) {
			t.Fatalf("unexpected legacy admin state: %v %+v", err, got)
		}
	}
}

func TestProfilePasswordChange(t *testing.T) {
	cfg := testConfig(t)
	cfg.Dev = false
	cfg.AdminUsername, cfg.AdminPassword = "admin@example.com", "initial-password"
	app, cleanup, err := initializeApp(t.Context(), cfg)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(cleanup)
	send := func(method, path, body string, cookies []*http.Cookie, headers map[string]string, want int) *httptest.ResponseRecorder {
		t.Helper()
		r := httptest.NewRequest(method, path, strings.NewReader(body))
		r.Header.Set("Content-Type", "application/json")
		for key, value := range headers {
			r.Header.Set(key, value)
		}
		for _, cookie := range cookies {
			r.AddCookie(cookie)
		}
		w := httptest.NewRecorder()
		app.Server.Handler.ServeHTTP(w, r)
		if w.Code != want {
			t.Fatalf("%s %s: %d %s", method, path, w.Code, w.Body.String())
		}
		if strings.Contains(w.Body.String(), "password_hash") || strings.Contains(w.Body.String(), "$2a$") {
			t.Fatal("response exposed password hash")
		}
		return w
	}
	login := func(password string, want int) []*http.Cookie {
		t.Helper()
		r := httptest.NewRequest("POST", "/auth/basic/login", nil)
		r.SetBasicAuth(cfg.AdminUsername, password)
		return send("POST", "/auth/basic/login", "", nil, map[string]string{
			"Authorization": r.Header.Get("Authorization"), "X-Requested-With": "calcside",
		}, want).Result().Cookies()
	}
	csrf := map[string]string{"X-Requested-With": "calcside"}
	cookies, otherSession := login(cfg.AdminPassword, 200), login(cfg.AdminPassword, 200)
	me := send("GET", "/api/v1/me", "", cookies, nil, 200)
	if !strings.Contains(me.Body.String(), `"has_password":true`) || !strings.Contains(me.Body.String(), `"is_admin":true`) {
		t.Fatal("profile does not expose local administrator status")
	}
	body := `{"current_password":"initial-password","new_password":"changed-password"}`
	send("POST", "/api/v1/me/password", body, nil, csrf, 401)
	send("POST", "/api/v1/me/password", body, cookies, nil, 403)
	send("POST", "/api/v1/me/password", `{"current_password":"wrong","new_password":"changed-password"}`, cookies, csrf, 403)
	send("POST", "/api/v1/me/password", `{"current_password":"initial-password","new_password":"short"}`, cookies, csrf, 400)
	send("POST", "/api/v1/me/password", `{"current_password":"initial-password","new_password":"`+strings.Repeat("a", 73)+`"}`, cookies, csrf, 400)
	created := send("POST", "/api/v1/keys", `{"name":"profile-key"}`, cookies, csrf, 201)
	var key map[string]any
	if err := json.Unmarshal(created.Body.Bytes(), &key); err != nil {
		t.Fatal(err)
	}
	send("POST", "/api/v1/me/password", body, nil, map[string]string{"Authorization": "Bearer " + key["secret"].(string)}, 403)
	changed := send("POST", "/api/v1/me/password", body, cookies, csrf, 200)
	cleared := changed.Result().Cookies()
	if len(cleared) != 1 || cleared[0].Name != auth.SessionCookie || cleared[0].MaxAge != -1 {
		t.Fatal("password change did not clear session cookie")
	}
	send("GET", "/api/v1/me", "", cookies, nil, 401)
	send("GET", "/api/v1/me", "", otherSession, nil, 401)
	login(cfg.AdminPassword, 401)
	fresh := login("changed-password", 200)
	send("GET", "/api/v1/me", "", fresh, nil, 200)
}

func TestArtifactsUseConsoleOrigin(t *testing.T) {
	cfg := testConfig(t)
	nd := node.Build(node.Config{Limits: cfg.ExecLimits()})
	t.Cleanup(nd.Close)
	worker := httptest.NewServer(remote.NewHandler(nd.Manager, []byte(cfg.WorkerKey)))
	t.Cleanup(worker.Close)
	cfg.ConsoleOrigin = "https://console.example.com"
	cfg.ArtifactPreviewBaseURL = "https://reports.example.net"
	app, cleanup, err := initializeApp(t.Context(), cfg)
	if err != nil {
		t.Fatal(err)
	}
	defer cleanup()
	h := app.Server.Handler
	registerWorker(t, app.Internal.Handler, cfg.WorkerKey, "worker-test", strings.TrimPrefix(worker.URL, "http://"))
	created := request(t, h, "POST", "/api/v1/instances", `{"capabilities":{"fs":{}}}`, http.StatusCreated)
	id := created["instance"].(map[string]any)["id"].(string)
	request(t, h, "POST", "/api/v1/instances/"+id+"/exec", `{"code":"fs.write(\"report.html\", \"<h1>Report</h1>\")"}`, http.StatusOK)
	preview := request(t, h, "POST", "/api/v1/instances/"+id+"/artifacts/preview", `{"path":"report.html","mode":"static"}`, http.StatusOK)
	r := httptest.NewRequest("GET", preview["preview_url"].(string), nil)
	w := httptest.NewRecorder()
	h.ServeHTTP(w, r)
	if w.Code != http.StatusOK || !strings.HasSuffix(r.URL.Hostname(), ".reports.example.net") {
		t.Fatalf("isolated preview unavailable: %d", w.Code)
	}
	if !strings.Contains(w.Header().Get("Content-Security-Policy"), "frame-ancestors "+cfg.ConsoleOrigin) {
		t.Fatal("preview CSP did not use the console origin")
	}
}

func TestServingWiring(t *testing.T) {
	// Remote-only: the API always schedules; workers run their own
	// agent — never the API.
	cfg := testConfig(t)
	app, cleanup, err := initializeApp(t.Context(), cfg)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(cleanup)
	if app.Serving == nil || app.Internal == nil {
		t.Fatal("remote serving topology wrong")
	}
	// Internal routes are absent from the client-facing listener (404),
	// even with a valid HMAC signature, and authenticated on the internal listener.
	body := `{"node_id":"w1","boot_id":"b1","capacity":4,"addr":"127.0.0.1:8090"}`
	signedClient := httptest.NewRequest("POST", "/internal/v1/nodes/register", strings.NewReader(body))
	signedClient.Header.Set("Content-Type", "application/json")
	remote.SignRequest([]byte(cfg.WorkerKey), "w1", signedClient, []byte(body), time.Now())
	wClient := httptest.NewRecorder()
	app.Server.Handler.ServeHTTP(wClient, signedClient)
	if wClient.Code != http.StatusNotFound {
		t.Fatalf("client-facing /internal/v1/nodes/register: want 404, got %d", wClient.Code)
	}
	w := httptest.NewRecorder()
	app.Internal.Handler.ServeHTTP(w, httptest.NewRequest("POST",
		"/internal/v1/nodes/register", strings.NewReader(`{}`)))
	if w.Code != http.StatusUnauthorized {
		t.Fatalf("internal callback mount: %d", w.Code)
	}

	// DualMountInternal opt-in temporarily mounts /internal/v1/* on the
	// client-facing listener for rolling upgrades.
	dualCfg := testConfig(t)
	dualCfg.DualMountInternal = true
	dualApp, dualCleanup, err := initializeApp(t.Context(), dualCfg)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(dualCleanup)
	wDual := httptest.NewRecorder()
	dualApp.Server.Handler.ServeHTTP(wDual, httptest.NewRequest("POST",
		"/internal/v1/nodes/register", strings.NewReader(`{}`)))
	if wDual.Code != http.StatusUnauthorized {
		t.Fatalf("dual-mount client-facing callback: want 401, got %d", wDual.Code)
	}
}

func TestCloudProvidersLocalWiring(t *testing.T) {
	opDir := t.TempDir()
	objDir := t.TempDir()
	if err := os.WriteFile(filepath.Join(opDir, "worker_shared_key"), []byte("mounted-api-worker-key\n"), 0o600); err != nil {
		t.Fatal(err)
	}
	// 32 zero bytes base64-encoded.
	if err := os.WriteFile(filepath.Join(opDir, "secret_key"), []byte("AAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAA=\n"), 0o600); err != nil {
		t.Fatal(err)
	}

	cfg := testConfig(t)
	cfg.WorkerKey = ""
	cfg.SecretKey = ""
	cfg.Cloud = cloud.ProviderConfig{
		ObjectStoreProvider: cloud.ProviderLocal,
		LocalObjectDir:      objDir,
		KeyProvider:         cloud.ProviderLocal,
		SecretSource:        cloud.ProviderLocal,
		LocalOperatorDir:    opDir,
	}
	app, cleanup, err := initializeApp(t.Context(), cfg)
	if err != nil {
		t.Fatalf("initializeApp with documented local cloud config: %v", err)
	}
	t.Cleanup(cleanup)
	if app.ObjectStore == nil || app.KeyProvider == nil || app.SecretSource == nil {
		t.Fatalf("cloud providers not wired: obj=%v kp=%v src=%v", app.ObjectStore != nil, app.KeyProvider != nil, app.SecretSource != nil)
	}
	if err := app.ObjectStore.Check(t.Context()); err != nil {
		t.Fatalf("ObjectStore.Check: %v", err)
	}
	if id, err := app.KeyProvider.ActiveKeyID(t.Context()); err != nil || id != cloud.DefaultLocalKeyID {
		t.Fatalf("ActiveKeyID: %q err=%v", id, err)
	}

	// Unknown provider refuses startup before serving.
	badCfg := testConfig(t)
	badCfg.Cloud.ObjectStoreProvider = "unsupported"
	if _, cleanup, err := initializeApp(t.Context(), badCfg); err == nil {
		if cleanup != nil {
			cleanup()
		}
		t.Fatal("expected unknown provider to fail startup")
	}

	// Missing required worker_shared_key refuses startup before serving.
	missingCfg := cfg
	missingCfg.Cloud.LocalOperatorDir = t.TempDir()
	if _, cleanup, err := initializeApp(t.Context(), missingCfg); err == nil {
		if cleanup != nil {
			cleanup()
		}
		t.Fatal("expected missing worker_shared_key to fail startup")
	}
}

func TestWorkerRegistersThroughInternalListener(t *testing.T) {
	cfg := testConfig(t)
	st, err := store.Open(t.Context(), types.DriverSQLite, cfg.DSN)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { st.Close() })

	app, cleanup, err := initializeApp(t.Context(), cfg)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(cleanup)

	clientSrv := httptest.NewServer(app.Server.Handler)
	t.Cleanup(clientSrv.Close)
	internalSrv := httptest.NewServer(app.Internal.Handler)
	t.Cleanup(internalSrv.Close)

	nd := node.Build(node.Config{Limits: cfg.ExecLimits()})
	t.Cleanup(nd.Close)
	workerSrv := httptest.NewServer(remote.NewHandler(nd.Manager, []byte(cfg.WorkerKey)))
	t.Cleanup(workerSrv.Close)

	// Worker targeting the client-facing listener cannot register (404).
	badCtl := &poolControl{base: clientSrv.URL, hc: clientSrv.Client(), nodeID: "w-client", key: []byte(cfg.WorkerKey)}
	if _, err := badCtl.RegisterNode(t.Context(), &runtime.NodeRegisterRequest{
		NodeID: "w-client", BootID: "b1", Capacity: 4,
		Addr: strings.TrimPrefix(workerSrv.URL, "http://"),
	}); err == nil {
		t.Fatal("worker registered through client-facing listener")
	}

	// Worker targeting the internal listener registers and heartbeats to Ready.
	goodCtl := &poolControl{base: internalSrv.URL, hc: internalSrv.Client(), nodeID: "w-internal", key: []byte(cfg.WorkerKey)}
	agent, err := nodeagent.New(nodeagent.Options{
		Control: goodCtl, Runtime: nd.Manager, NodeID: "w-internal", BootID: "boot-int",
		AdvertiseAddr: strings.TrimPrefix(workerSrv.URL, "http://"),
		Capacity:      4, PollInterval: 20 * time.Millisecond, CallTimeout: 5 * time.Second,
	})
	if err != nil {
		t.Fatal(err)
	}
	ctx, cancel := context.WithCancel(t.Context())
	done := make(chan struct{})
	go func() { defer close(done); _ = agent.Run(ctx) }()
	t.Cleanup(func() { cancel(); <-done })

	deadline := time.Now().Add(5 * time.Second)
	for time.Now().Before(deadline) && !agent.Ready() {
		time.Sleep(15 * time.Millisecond)
	}
	if !agent.Ready() {
		t.Fatal("worker agent never became ready via internal listener")
	}
	nodes, err := st.ListServingNodes(t.Context(), time.Now())
	if err != nil || len(nodes) != 1 || nodes[0].NodeID != "w-internal" {
		t.Fatalf("expected w-internal registered via internal listener: nodes=%+v err=%v", nodes, err)
	}
}
