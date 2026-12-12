package vault

import (
	"context"
	"encoding/base64"
	"encoding/json"
	"strings"
	"testing"

	_ "calcside/cmd/calcside/internal/gormstore"
	"calcside/cmd/calcside/internal/service"
	"calcside/cmd/calcside/internal/service/access"
	"calcside/cmd/calcside/internal/vaultcipher"
	"calcside/internal/cloud"
	"calcside/internal/runtime"
	"calcside/internal/store"
	"calcside/internal/store/storetest"
	"calcside/internal/types"
)

func testCipher(t *testing.T) *vaultcipher.Cipher {
	t.Helper()
	c, err := vaultcipher.NewCipher(base64.StdEncoding.EncodeToString([]byte("0123456789abcdef0123456789abcdef")))
	if err != nil {
		t.Fatal(err)
	}
	return c
}

func testSvc(t *testing.T, cipher *vaultcipher.Cipher) (*Service, store.Store, *store.User) {
	t.Helper()
	ctx := context.Background()
	st, err := store.Open(ctx, "sqlite", storetest.SQLite(t))
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { st.Close() })
	u, err := st.UpsertUserByEmail(ctx, "u@x.com", "", "")
	if err != nil {
		t.Fatal(err)
	}
	return New(st, cipher, access.New(st)), st, u
}

func addVaultSecret(t *testing.T, st store.Store, c *vaultcipher.Cipher, u *store.User, name, value string, domains []string) {
	t.Helper()
	ct, err := c.Seal([]byte(value), u.ID+"/"+name)
	if err != nil {
		t.Fatal(err)
	}
	if err := st.CreateSecret(context.Background(), &store.Secret{
		UserID: u.ID, WorkspaceID: store.PersonalWorkspaceID(u.ID), Name: name, Ciphertext: ct, AllowedDomains: domains,
	}); err != nil {
		t.Fatal(err)
	}
}

// parseSecrets is the spec.secrets map as it arrives from a request.
func parseSecrets(t *testing.T, specJSON string) map[string]runtime.SecretSpec {
	t.Helper()
	var spec runtime.Spec
	if err := json.Unmarshal([]byte(specJSON), &spec); err != nil {
		t.Fatal(err)
	}
	return spec.Secrets
}

func TestResolve(t *testing.T) {
	ctx := context.Background()
	c := testCipher(t)
	svc, st, u := testSvc(t, c)
	addVaultSecret(t, st, c, u, "GH_TOKEN", "ghp_x", []string{"*.github.com", "api.github.com"})

	cases := []struct {
		name    string
		spec    string
		wantErr string
	}{
		{"ref ok", `{"secrets":{"T":{"ref":"GH_TOKEN"}}}`, ""},
		{"narrowed ok", `{"secrets":{"T":{"ref":"GH_TOKEN","allowed_domains":["api.github.com","*.github.com"]}}}`, ""},
		{"narrow wildcard ok", `{"secrets":{"T":{"ref":"GH_TOKEN","allowed_domains":["*.api.github.com"]}}}`, ""},
		{"widened", `{"secrets":{"T":{"ref":"GH_TOKEN","allowed_domains":["other.com"]}}}`, "not covered"},
		{"widened bare", `{"secrets":{"T":{"ref":"GH_TOKEN","allowed_domains":["github.com"]}}}`, "not covered"},
		{"unknown ref", `{"secrets":{"T":{"ref":"NOPE"}}}`, "unknown vault ref"},
		{"inline no domains", `{"secrets":{"T":{"value":"v"}}}`, ""},
		{"inline ok", `{"secrets":{"T":{"value":"v","allowed_domains":["x.com"]}}}`, ""},
		{"both ref+value", `{"secrets":{"T":{"ref":"GH_TOKEN","value":"v","allowed_domains":["x.com"]}}}`, "exactly one"},
		{"neither", `{"secrets":{"T":{}}}`, "exactly one"},
	}
	for _, tc := range cases {
		_, _, err := svc.Resolve(ctx, store.PersonalWorkspaceID(u.ID), parseSecrets(t, tc.spec))
		if tc.wantErr == "" {
			if err != nil {
				t.Errorf("%s: unexpected error %v", tc.name, err)
			}
			continue
		}
		switch {
		case err == nil || !strings.Contains(err.Error(), tc.wantErr):
			t.Errorf("%s: want error containing %q, got %v", tc.name, tc.wantErr, err)
		case strings.Contains(err.Error(), "ghp_x"):
			t.Errorf("%s: error leaks value: %v", tc.name, err)
		}
	}
}

// A legacy vault secret with no allowlist cannot be resolved without explicit
// narrowing, and succeeds when narrowed to explicit allowed_domains.
func TestResolveLegacyUnrestrictedVaultSecretRequiresNarrowing(t *testing.T) {
	ctx := context.Background()
	c := testCipher(t)
	svc, st, u := testSvc(t, c)
	addVaultSecret(t, st, c, u, "WIDE", "vault-secret-1", nil)
	ws := store.PersonalWorkspaceID(u.ID)

	// Without explicit allowed_domains in spec, legacy empty-domain secret is refused.
	if _, _, err := svc.Resolve(ctx, ws, parseSecrets(t, `{"secrets":{"T":{"ref":"WIDE"}}}`)); err == nil || !strings.Contains(err.Error(), "allowed_domains") {
		t.Fatalf("expected allowed_domains requirement for legacy unrestricted secret, got %v", err)
	}

	// Narrowing in spec to explicit allowed_domains succeeds and opens legacy ciphertext.
	out, sanitized, err := svc.Resolve(ctx, ws,
		parseSecrets(t, `{"secrets":{"T":{"ref":"WIDE","allowed_domains":["a.example"]}}}`))
	if err != nil {
		t.Fatal(err)
	}
	if len(out) != 1 || out[0].Value != "vault-secret-1" {
		t.Fatalf("resolved: %+v", out)
	}
	if got := out[0].AllowedDomains; len(got) != 1 || got[0] != "a.example" {
		t.Fatalf("effective domains: %v", got)
	}
	if sanitized["T"].Source != types.SecretVault || sanitized["T"].Ref != "WIDE" {
		t.Fatalf("sanitized: %+v", sanitized["T"])
	}
}

func TestVaultScopedVersionedEncryptionAndExplicitDomains(t *testing.T) {
	ctx := context.Background()
	c := testCipher(t)
	svc, st, u := testSvc(t, c)
	ws := store.PersonalWorkspaceID(u.ID)
	scope, err := cloud.NewTenantScope(ws)
	if err != nil {
		t.Fatal(err)
	}
	actor := service.Actor{UserID: u.ID, WorkspaceID: ws, ActiveWorkspace: scope, Kind: types.AuthSession}

	// Creating a vault secret without allowed_domains is rejected.
	if _, err := svc.Create(ctx, actor, "NO_DOMAINS", "val", nil); err == nil || !strings.Contains(err.Error(), "allowed_domains") {
		t.Fatalf("expected error creating secret without allowed_domains, got %v", err)
	}

	// Creating with explicit allowed_domains writes a versioned envelope (CSK1).
	sec, err := svc.Create(ctx, actor, "SCOPED_KEY", "top-secret-val", []string{"api.example.com"})
	if err != nil {
		t.Fatal(err)
	}
	keyID, versioned, err := cloud.ParseEnvelopeKeyID(sec.Ciphertext)
	if err != nil || !versioned || keyID != cloud.DefaultLocalKeyID {
		t.Fatalf("expected versioned envelope, got keyID=%q versioned=%v err=%v", keyID, versioned, err)
	}

	// Clearing allowed_domains via Update is rejected.
	empty := []string{}
	if _, err := svc.Update(ctx, actor, sec.ID, nil, &empty); err == nil || !strings.Contains(err.Error(), "allowed_domains") {
		t.Fatalf("expected error clearing allowed_domains, got %v", err)
	}

	// Resolving in the owning workspace decrypts cleanly.
	out, _, err := svc.Resolve(ctx, ws, parseSecrets(t, `{"secrets":{"K":{"ref":"SCOPED_KEY"}}}`))
	if err != nil || len(out) != 1 || out[0].Value != "top-secret-val" {
		t.Fatalf("owning workspace resolve failed: out=%+v err=%v", out, err)
	}

	// Moving the ciphertext row into another workspace MUST fail decryption
	// (AAD + workspace scope binding).
	u2, err := st.UpsertUserByEmail(ctx, "other@x.com", "", "")
	if err != nil {
		t.Fatal(err)
	}
	ws2 := store.PersonalWorkspaceID(u2.ID)
	if err := st.CreateSecret(ctx, &store.Secret{
		UserID: u.ID, WorkspaceID: ws2, Name: "SCOPED_KEY",
		Ciphertext: sec.Ciphertext, AllowedDomains: []string{"api.example.com"},
	}); err != nil {
		t.Fatal(err)
	}
	if _, _, err := svc.Resolve(ctx, ws2, parseSecrets(t, `{"secrets":{"K":{"ref":"SCOPED_KEY"}}}`)); err == nil {
		t.Fatal("cross-workspace ciphertext unexpectedly decrypted")
	}
}

func TestResolveVaultRefWithoutKey(t *testing.T) {
	ctx := context.Background()
	svc, _, u := testSvc(t, nil)
	_, _, err := svc.Resolve(ctx, store.PersonalWorkspaceID(u.ID), parseSecrets(t, `{"secrets":{"T":{"ref":"GH_TOKEN"}}}`))
	if err == nil || !strings.Contains(err.Error(), "disabled") {
		t.Fatalf("expected disabled error, got %v", err)
	}
	// Inline secrets still work without a cipher.
	if _, _, err := svc.Resolve(ctx, store.PersonalWorkspaceID(u.ID),
		parseSecrets(t, `{"secrets":{"T":{"value":"v","allowed_domains":["x.com"]}}}`)); err != nil {
		t.Fatalf("inline secret without key: %v", err)
	}
}

// The descriptors persisted with an instance must never carry a value.
func TestResolveSanitizesInlineValues(t *testing.T) {
	ctx := context.Background()
	svc, _, u := testSvc(t, testCipher(t))
	var spec runtime.Spec
	if err := json.Unmarshal([]byte(
		`{"secrets":{"INL":{"value":"SUPERSECRETINLINE","allowed_domains":["x.com"]}},"env":{"A":"1"}}`), &spec); err != nil {
		t.Fatal(err)
	}
	_, sanitized, err := svc.Resolve(ctx, store.PersonalWorkspaceID(u.ID), spec.Secrets)
	if err != nil {
		t.Fatal(err)
	}
	raw := spec.Sanitized(sanitized)
	if strings.Contains(string(raw), "SUPERSECRETINLINE") {
		t.Fatalf("inline value survived sanitization: %s", raw)
	}
	var parsed map[string]any
	if err := json.Unmarshal(raw, &parsed); err != nil {
		t.Fatal(err)
	}
	ss := parsed["secrets"].(map[string]any)["INL"].(map[string]any)
	if ss["source"] != "inline" || ss["value"] != nil {
		t.Fatalf("sanitized spec wrong: %v", ss)
	}
}

// Describe runs identical checks to Resolve — shape, existence,
// narrowing — but never decrypts: corrupted ciphertext still passes,
// and only Resolve fails on Open.
func TestDescribe(t *testing.T) {
	ctx := context.Background()
	c := testCipher(t)
	svc, st, u := testSvc(t, c)
	addVaultSecret(t, st, c, u, "GH_TOKEN", "ghp_x", []string{"*.github.com"})
	ws := store.PersonalWorkspaceID(u.ID)

	san, err := svc.Describe(ctx, ws, parseSecrets(t, `{"secrets":{"T":{"ref":"GH_TOKEN","allowed_domains":["api.github.com"]}}}`))
	if err != nil {
		t.Fatal(err)
	}
	if san["T"].Ref != "GH_TOKEN" || len(san["T"].AllowedDomains) != 1 || san["T"].Source != types.SecretVault {
		t.Fatalf("descriptor: %+v", san["T"])
	}
	if _, err := svc.Describe(ctx, ws, parseSecrets(t, `{"secrets":{"T":{"ref":"GH_TOKEN","allowed_domains":["other.com"]}}}`)); err == nil || !strings.Contains(err.Error(), "not covered") {
		t.Fatalf("widening accepted: %v", err)
	}
	if _, err := svc.Describe(ctx, ws, parseSecrets(t, `{"secrets":{"T":{"ref":"NOPE"}}}`)); err == nil || !strings.Contains(err.Error(), "unknown vault ref") {
		t.Fatalf("unknown ref accepted: %v", err)
	}
	// Corrupt the ciphertext: Describe still passes (no Open), Resolve fails.
	sec, err := st.GetSecretByName(ctx, ws, "GH_TOKEN")
	if err != nil {
		t.Fatal(err)
	}
	sec.Ciphertext = []byte("corrupted-ciphertext")
	if err := st.UpdateSecret(ctx, sec); err != nil {
		t.Fatal(err)
	}
	if _, err := svc.Describe(ctx, ws, parseSecrets(t, `{"secrets":{"T":{"ref":"GH_TOKEN"}}}`)); err != nil {
		t.Fatalf("describe decrypted: %v", err)
	}
	if _, _, err := svc.Resolve(ctx, ws, parseSecrets(t, `{"secrets":{"T":{"ref":"GH_TOKEN"}}}`)); err == nil {
		t.Fatal("corrupted ciphertext resolved")
	}
}
