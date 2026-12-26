package connection

import (
	"context"
	"encoding/base64"
	"encoding/json"
	"testing"

	_ "calcside/cmd/calcside/internal/gormstore"
	"calcside/cmd/calcside/internal/service"
	"calcside/cmd/calcside/internal/service/access"
	"calcside/cmd/calcside/internal/vaultcipher"
	capext "calcside/internal/capability/ext"
	"calcside/internal/store"
	"calcside/internal/store/storetest"
	"calcside/internal/types"
)

type fakePinner struct {
	manifests map[string]*capext.CapabilityManifest
}

func (f *fakePinner) Pin(_ context.Context, source, sum string) (string, string, error) {
	if sum == "" {
		sum = "h1:testsum"
	}
	return source, sum, nil
}

func (f *fakePinner) Manifest(_ context.Context, source, _ string) (*capext.CapabilityManifest, error) {
	return f.manifests[source], nil
}

func TestConnectionLifecycleAndSecretSealing(t *testing.T) {
	ctx := context.Background()
	st, err := store.Open(ctx, "sqlite", storetest.SQLite(t))
	if err != nil {
		t.Fatal(err)
	}
	defer st.Close()

	u, err := st.UpsertUserByEmail(ctx, "owner@example.com", "Owner", "")
	if err != nil {
		t.Fatal(err)
	}
	wsID := store.PersonalWorkspaceID(u.ID)
	ac := access.New(st)
	cipher, err := vaultcipher.NewCipher(base64.StdEncoding.EncodeToString([]byte("0123456789abcdef0123456789abcdef")))
	if err != nil {
		t.Fatal(err)
	}
	pinner := &fakePinner{
		manifests: map[string]*capext.CapabilityManifest{
			"contrib/github@0.2.0": {
				Name:    "github",
				Version: "0.2.0",
				Config: []capext.ConfigField{
					{Name: "base_url", Type: "string", Default: "https://api.github.com"},
					{Name: "token", Type: "secret"},
				},
			},
		},
	}
	svc := New(st, ac, cipher, pinner)
	actor := service.Actor{UserID: u.ID, WorkspaceID: wsID, Kind: types.AuthSession}

	created, err := svc.Create(ctx, actor, CreateRequest{
		Name:    "github-prod",
		Source:  "contrib/github@0.2.0",
		Secrets: map[string]string{"token": "ghp_secret123"},
	})
	if err != nil {
		t.Fatalf("create: %v", err)
	}
	if created.ExtensionFamily != "contrib/github" {
		t.Fatalf("family=%q", created.ExtensionFamily)
	}
	if len(created.AllowedDomains) != 1 || created.AllowedDomains[0] != "api.github.com" {
		t.Fatalf("expected auto-derived domain api.github.com, got %v", created.AllowedDomains)
	}
	// JSON serialization must never include plaintext or ciphertext.
	raw, _ := json.Marshal(created)
	if string(raw) == "" || json.Valid(raw) == false {
		t.Fatalf("invalid json: %s", raw)
	}
	if contains(string(raw), "ghp_secret123") {
		t.Fatalf("secret leaked in JSON: %s", raw)
	}

	// Update non-secret config without re-sending secrets -> secret preserved.
	updated, err := svc.Update(ctx, actor, created.ID, UpdateRequest{
		Config: json.RawMessage(`{"base_url":"https://ghe.corp.example/api/v3"}`),
	})
	if err != nil {
		t.Fatalf("update: %v", err)
	}
	if len(updated.SecretFields) != 1 || updated.SecretFields[0] != "token" {
		t.Fatalf("secret field lost on update: %v", updated.SecretFields)
	}

	// Resolve with decrypt=true opens the secret; decrypt=false does not.
	desc, err := svc.ResolveByName(ctx, wsID, "github-prod", false)
	if err != nil || len(desc.Secrets) != 0 {
		t.Fatalf("describe should not decrypt: %+v err=%v", desc, err)
	}
	resolved, err := svc.ResolveByName(ctx, wsID, "github-prod", true)
	if err != nil || resolved.Secrets["token"] != "ghp_secret123" {
		t.Fatalf("resolve failed: %+v err=%v", resolved, err)
	}
}

func contains(s, sub string) bool {
	return len(sub) > 0 && len(s) >= len(sub) && (s == sub || (len(s) > len(sub) && indexString(s, sub) >= 0))
}

func indexString(s, sub string) int {
	for i := 0; i <= len(s)-len(sub); i++ {
		if s[i:i+len(sub)] == sub {
			return i
		}
	}
	return -1
}
