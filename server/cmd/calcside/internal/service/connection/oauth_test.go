package connection

import (
	"context"
	"encoding/base64"
	"encoding/json"
	"fmt"
	"net/http"
	"net/http/httptest"
	"net/url"
	"sync"
	"testing"
	"time"

	_ "calcside/cmd/calcside/internal/gormstore"
	"calcside/cmd/calcside/internal/service"
	"calcside/cmd/calcside/internal/service/access"
	"calcside/cmd/calcside/internal/vaultcipher"
	capext "calcside/internal/capability/ext"
	"calcside/internal/store"
	"calcside/internal/store/storetest"
	"calcside/internal/types"
)

func TestOAuthAuthorizationCodeExchangeAndAutoRefresh(t *testing.T) {
	ctx := context.Background()
	st, err := store.Open(ctx, "sqlite", storetest.SQLite(t))
	if err != nil {
		t.Fatal(err)
	}
	defer st.Close()

	u, err := st.UpsertUserByEmail(ctx, "oauth@example.com", "OAuth Admin", "")
	if err != nil {
		t.Fatal(err)
	}
	wsID := store.PersonalWorkspaceID(u.ID)
	ac := access.New(st)
	cipher, err := vaultcipher.NewCipher(base64.StdEncoding.EncodeToString([]byte("0123456789abcdef0123456789abcdef")))
	if err != nil {
		t.Fatal(err)
	}

	// Local RFC 6749 + PKCE S256 mock OAuth 2.0 server.
	var mu sync.Mutex
	issuedChallenge := ""
	refreshCount := 0
	oauthSrv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		switch r.URL.Path {
		case "/authorize":
			mu.Lock()
			issuedChallenge = r.URL.Query().Get("code_challenge")
			mu.Unlock()
			w.WriteHeader(http.StatusOK)
		case "/token":
			_ = r.ParseForm()
			w.Header().Set("Content-Type", "application/json")
			switch r.Form.Get("grant_type") {
			case "authorization_code":
				if r.Form.Get("client_id") != "cid-1" || r.Form.Get("client_secret") != "csec-1" {
					w.WriteHeader(http.StatusUnauthorized)
					_, _ = w.Write([]byte(`{"error":"invalid_client"}`))
					return
				}
				mu.Lock()
				wantChallenge := issuedChallenge
				mu.Unlock()
				if pkceS256(r.Form.Get("code_verifier")) != wantChallenge {
					w.WriteHeader(http.StatusBadRequest)
					_, _ = w.Write([]byte(`{"error":"invalid_grant","error_description":"pkce mismatch"}`))
					return
				}
				_, _ = w.Write([]byte(`{"access_token":"tok_v1","refresh_token":"rt_v1","expires_in":120,"scope":"repo read:user"}`))
			case "refresh_token":
				if r.Form.Get("refresh_token") != "rt_v1" {
					w.WriteHeader(http.StatusBadRequest)
					_, _ = w.Write([]byte(`{"error":"invalid_grant"}`))
					return
				}
				mu.Lock()
				refreshCount++
				n := refreshCount
				mu.Unlock()
				_, _ = fmt.Fprintf(w, `{"access_token":"tok_v2_%d","refresh_token":"rt_v2","expires_in":3600}`, n)
			default:
				w.WriteHeader(http.StatusBadRequest)
			}
		}
	}))
	defer oauthSrv.Close()

	pinner := &fakePinner{
		manifests: map[string]*capext.CapabilityManifest{
			"contrib/github@0.2.0": {
				Name:    "github",
				Version: "0.2.0",
				Config: []capext.ConfigField{
					{Name: "base_url", Type: "string", Default: "https://api.github.com"},
					{Name: "token", Type: "secret"},
				},
				OAuth: &capext.OAuthSpec{
					AuthorizationURL: oauthSrv.URL + "/authorize",
					TokenURL:         oauthSrv.URL + "/token",
					DefaultScopes:    []string{"repo", "read:user"},
					TokenField:       "token",
				},
			},
		},
	}

	now := time.Date(2026, 12, 26, 10, 0, 0, 0, time.UTC)
	svc := New(st, ac, cipher, pinner)
	svc.SetHTTPClient(oauthSrv.Client())
	svc.SetNow(func() time.Time { return now })

	actor := service.Actor{UserID: u.ID, WorkspaceID: wsID, Kind: types.AuthSession}
	conn, err := svc.Create(ctx, actor, CreateRequest{
		Name:     "github-oauth",
		Source:   "contrib/github@0.2.0",
		AuthType: "oauth2",
		Secrets: map[string]string{
			"oauth_client_id":     "cid-1",
			"oauth_client_secret": "csec-1",
		},
	})
	if err != nil {
		t.Fatalf("create oauth connection: %v", err)
	}

	// 1. Start OAuth flow -> capture PKCE challenge and state.
	start, err := svc.StartOAuth(ctx, actor, conn.ID, "http://localhost:5173/api/v1/oauth/connections/callback")
	if err != nil {
		t.Fatalf("start oauth: %v", err)
	}
	parsedAuth, err := url.Parse(start.AuthorizeURL)
	if err != nil {
		t.Fatal(err)
	}
	// Hit /authorize to record challenge on mock server.
	resp, err := oauthSrv.Client().Get(start.AuthorizeURL)
	if err != nil {
		t.Fatal(err)
	}
	resp.Body.Close()

	// 2. Complete callback -> exchanges code for tok_v1 + rt_v1.
	connected, err := svc.CompleteOAuth(ctx, actor, parsedAuth.Query().Get("state"), "code_123")
	if err != nil {
		t.Fatalf("complete oauth: %v", err)
	}
	if len(connected.SecretFields) != 1 || connected.SecretFields[0] != "token" {
		t.Fatalf("expected mapped token field, got %v", connected.SecretFields)
	}

	// 3. Resolve before expiry -> returns tok_v1 without refreshing.
	res1, err := svc.ResolveByName(ctx, wsID, "github-oauth", true)
	if err != nil || res1.Secrets["token"] != "tok_v1" {
		t.Fatalf("resolve1: %+v err=%v", res1, err)
	}

	// 4. Advance clock past expiry leeway -> concurrent resolves refresh once!
	now = now.Add(90 * time.Second)
	var wg sync.WaitGroup
	tokens := make([]string, 4)
	for i := range tokens {
		wg.Add(1)
		go func(idx int) {
			defer wg.Done()
			r, rerr := svc.ResolveByName(ctx, wsID, "github-oauth", true)
			if rerr != nil {
				t.Errorf("concurrent resolve %d: %v", idx, rerr)
				return
			}
			tokens[idx] = r.Secrets["token"]
		}(i)
	}
	wg.Wait()
	if refreshCount != 1 {
		t.Fatalf("expected single refresh under concurrency, got %d", refreshCount)
	}
	for i, tok := range tokens {
		if tok != "tok_v2_1" {
			t.Fatalf("token[%d]=%q want tok_v2_1", i, tok)
		}
	}

	// 5. Revoke clears token and marks disconnected.
	revoked, err := svc.RevokeOAuth(ctx, actor, conn.ID)
	if err != nil {
		t.Fatalf("revoke: %v", err)
	}
	var cfg map[string]any
	_ = json.Unmarshal(revoked.Config, &cfg)
	if cfg["oauth_status"] != "disconnected" {
		t.Fatalf("expected disconnected status, got %v", cfg["oauth_status"])
	}
	if len(revoked.SecretFields) != 0 {
		t.Fatalf("expected cleared secret fields, got %v", revoked.SecretFields)
	}
}
