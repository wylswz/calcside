package api

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"log/slog"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
	"time"

	"github.com/gin-gonic/gin"

	"calcside/cmd/calcside/internal/artifact"
	"calcside/cmd/calcside/internal/audit"
	"calcside/cmd/calcside/internal/auth"
	"calcside/cmd/calcside/internal/service"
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
	"calcside/internal/observability"
	"calcside/internal/runtime/instance"
	"calcside/internal/store"
	"calcside/internal/store/storetest"
	"calcside/internal/types"
)

func TestSanitized5xxHidesSQLPathsAndWorkerAddresses(t *testing.T) {
	var logBuf bytes.Buffer
	prev := slog.Default()
	slog.SetDefault(slog.New(observability.NewRedactingJSONHandler(&logBuf, "calcside-api", nil)))
	defer slog.SetDefault(prev)

	w := httptest.NewRecorder()
	w.Header().Set(observability.HeaderRequestID, "req_corr_123")
	rawErr := service.Internal(errors.New("pq: syntax error in SELECT * FROM secrets at /var/lib/calcside/db worker 10.244.1.9:8090"))
	resp := fail(rawErr)
	if err := resp.write(w); err != nil {
		t.Fatal(err)
	}
	if w.Code != http.StatusInternalServerError {
		t.Fatalf("status=%d, want 500", w.Code)
	}
	body := w.Body.String()
	for _, leak := range []string{"SELECT * FROM secrets", "/var/lib/calcside", "10.244.1.9:8090", "pq:"} {
		if strings.Contains(body, leak) {
			t.Fatalf("5xx client response leaked %q: %s", leak, body)
		}
	}
	if !strings.Contains(body, "req_corr_123") {
		t.Fatalf("5xx response missing correlation request_id: %s", body)
	}
	// Underlying error + correlation id MUST appear in server logs for operators.
	logText := logBuf.String()
	if !strings.Contains(logText, "req_corr_123") || !strings.Contains(logText, "SELECT * FROM secrets") {
		t.Fatalf("server log missing correlated underlying error: %s", logText)
	}
}

func TestLogoutRequiresCSRFAndReadyzReflectsDependencies(t *testing.T) {
	e := newEnv(t)
	cookies := login(e, "csrf-logout@example.com")

	// Logout without X-Requested-With header must fail with 403 CSRF.
	code, m, _ := e.req("POST", "/auth/logout", "", nil, cookies)
	if code != http.StatusForbidden || m["error"].(map[string]any)["code"] != string(types.ErrCodeCSRF) {
		t.Fatalf("logout without CSRF: status=%d body=%v", code, m)
	}
	// Logout with X-Requested-With succeeds.
	code, _, _ = e.req("POST", "/auth/logout", "", map[string]string{"X-Requested-With": "calcside"}, cookies)
	if code != http.StatusOK {
		t.Fatalf("logout with CSRF: status=%d", code)
	}

	// Dependency-aware /readyz returns 503 when dependency check fails while /healthz stays 200.
	failReady := false
	r := newReadyTestHandler(t, func(context.Context) error {
		if failReady {
			return errors.New("db down")
		}
		return nil
	})
	w := httptest.NewRecorder()
	r.ServeHTTP(w, httptest.NewRequest(http.MethodGet, "/readyz", nil))
	if w.Code != http.StatusOK {
		t.Fatalf("healthy readyz: %d", w.Code)
	}
	failReady = true
	w = httptest.NewRecorder()
	r.ServeHTTP(w, httptest.NewRequest(http.MethodGet, "/readyz", nil))
	if w.Code != http.StatusServiceUnavailable {
		t.Fatalf("unhealthy readyz: %d, want 503", w.Code)
	}
	w = httptest.NewRecorder()
	r.ServeHTTP(w, httptest.NewRequest(http.MethodGet, "/healthz", nil))
	if w.Code != http.StatusOK {
		t.Fatalf("healthz during DB outage: %d, want 200", w.Code)
	}
}

func TestPanicRecoveryRedactsCookiesAndAuthHeaders(t *testing.T) {
	var logBuf bytes.Buffer
	prev := slog.Default()
	slog.SetDefault(slog.New(observability.NewRedactingJSONHandler(&logBuf, "calcside-api", nil)))
	defer slog.SetDefault(prev)

	r := newPanicTestHandler()
	req := httptest.NewRequest(http.MethodGet, "/panic", nil)
	req.AddCookie(&http.Cookie{Name: auth.SessionCookie, Value: "super-secret-cookie-value"})
	req.Header.Set("Authorization", "Bearer cs_secretbearervalue123456789012345")
	req.Header.Set(observability.HeaderTraceparent, "00-aaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaa-bbbbbbbbbbbbbbbb-01")
	w := httptest.NewRecorder()
	r.ServeHTTP(w, req)

	if w.Code != http.StatusInternalServerError {
		t.Fatalf("panic status=%d, want 500", w.Code)
	}
	var env map[string]any
	if err := json.Unmarshal(w.Body.Bytes(), &env); err != nil {
		t.Fatalf("panic response not JSON: %v", err)
	}
	logs := logBuf.String()
	for _, secret := range []string{"super-secret-cookie-value", "cs_secretbearervalue123456789012345"} {
		if strings.Contains(logs, secret) || strings.Contains(w.Body.String(), secret) {
			t.Fatalf("panic output leaked %q", secret)
		}
	}
	if !strings.Contains(w.Header().Get(observability.HeaderTraceparent), "00-aaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaa-") {
		t.Fatalf("missing correlated traceparent header: %q", w.Header().Get(observability.HeaderTraceparent))
	}
}

func newReadyTestHandler(t *testing.T, readyCheck func(context.Context) error) http.Handler {
	t.Helper()
	st, err := store.Open(context.Background(), "sqlite", storetest.SQLite(t))
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { st.Close() })
	reg := capability.NewRegistry()
	reg.Register(capfs.Factory())
	reg.Register(capio.Factory())
	limits := capability.ServerLimits{DefaultTTL: 15 * time.Minute, MaxTTL: 24 * time.Hour, MaxExecTimeout: 5 * time.Minute}
	mgr := instance.New(instance.Options{Engine: engine.New(4), Registry: reg, Limits: limits, EvalTimeout: time.Second, ReapInterval: time.Hour})
	t.Cleanup(mgr.StopReaper)
	ac := access.New(st)
	rec := audit.NewRecorder(st)
	t.Cleanup(rec.Close)
	vaultSvc := vault.New(st, nil, ac)
	sbx := sandbox.New(sandbox.Options{Store: st, Runtime: mgr, Secrets: vaultSvc, Audit: rec, Registry: reg, Limits: limits, Access: ac})
	appSvc, _ := appsvc.New(appsvc.Options{Store: st, Runtime: mgr, Sandbox: sbx, Access: ac, Audit: rec})
	authSvc := auth.NewService(st, false)
	t.Cleanup(authSvc.Close)
	previews, _ := NewArtifactPreviews(artifact.Config{}, sbx, nil)
	t.Cleanup(previews.Close)
	runSvc, _ := runsvc.New(runsvc.Options{Store: st, Runtime: mgr, Sandbox: sbx, Access: ac, Audit: rec})
	return Handler(Deps{
		IAM: iam.New(st, ac, sbx, 10, nil), Vault: vaultSvc,
		Application: appSvc, Module: mustModule(st, ac, reg, sbx),
		Policy: policysvc.New(st, ac), LLMProvider: llmprovidersvc.New(st, ac, mustExtRepo(t, st)),
		Audit: auditsvc.New(st, ac), Catalog: catalog.New(reg, nil),
		Sandbox: sbx, Access: ac, Workspace: workspacesvc.New(st, ac),
		Admin: adminsvc.New(st, mgr), Auth: authSvc, Previews: previews, Run: runSvc,
		ReadyCheck: readyCheck,
	})
}

func newPanicTestHandler() http.Handler {
	gin.SetMode(gin.ReleaseMode)
	r := gin.New()
	r.Use(correlationAndLog(), redactingRecovery())
	r.GET("/panic", func(c *gin.Context) {
		panic("boom with cs_secretbearervalue123456789012345")
	})
	return r
}
