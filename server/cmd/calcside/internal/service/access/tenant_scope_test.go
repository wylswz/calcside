package access

import (
	"context"
	"encoding/json"
	"errors"
	"sync/atomic"
	"testing"
	"time"

	_ "calcside/cmd/calcside/internal/gormstore"
	"calcside/cmd/calcside/internal/service"
	"calcside/internal/cloud"
	"calcside/internal/store"
	"calcside/internal/store/storetest"
	"calcside/internal/types"
)

// payloadSpyStore wraps a real Store and counts full-row tenant payload reads
// so tests can prove authorization fails BEFORE reading tenant payload rows.
type payloadSpyStore struct {
	store.Store
	payloadReads atomic.Int64
}

func (s *payloadSpyStore) GetInstance(ctx context.Context, workspaceID, id string) (*store.Instance, error) {
	s.payloadReads.Add(1)
	return s.Store.GetInstance(ctx, workspaceID, id)
}

func (s *payloadSpyStore) GetSecret(ctx context.Context, workspaceID, id string) (*store.Secret, error) {
	s.payloadReads.Add(1)
	return s.Store.GetSecret(ctx, workspaceID, id)
}

func (s *payloadSpyStore) GetPolicy(ctx context.Context, workspaceID, id string) (*store.Policy, error) {
	s.payloadReads.Add(1)
	return s.Store.GetPolicy(ctx, workspaceID, id)
}

func (s *payloadSpyStore) GetLLMProvider(ctx context.Context, workspaceID, id string) (*store.LLMProvider, error) {
	s.payloadReads.Add(1)
	return s.Store.GetLLMProvider(ctx, workspaceID, id)
}

func (s *payloadSpyStore) GetApplication(ctx context.Context, workspaceID, id string) (*store.Application, error) {
	s.payloadReads.Add(1)
	return s.Store.GetApplication(ctx, workspaceID, id)
}

func (s *payloadSpyStore) GetRun(ctx context.Context, workspaceID, id string) (*store.Run, error) {
	s.payloadReads.Add(1)
	return s.Store.GetRun(ctx, workspaceID, id)
}

func (s *payloadSpyStore) GetModule(ctx context.Context, workspaceID, id string) (*store.Module, error) {
	s.payloadReads.Add(1)
	return s.Store.GetModule(ctx, workspaceID, id)
}

func TestCrossWorkspaceAccessDeniesBeforePayloadRead(t *testing.T) {
	ctx := context.Background()
	raw, err := store.Open(ctx, "sqlite", storetest.SQLite(t))
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { raw.Close() })

	owner, err := raw.UpsertUserByEmail(ctx, "owner@example.com", "Owner", "")
	if err != nil {
		t.Fatal(err)
	}
	stranger, err := raw.UpsertUserByEmail(ctx, "stranger@example.com", "Stranger", "")
	if err != nil {
		t.Fatal(err)
	}
	wsOwner := store.PersonalWorkspaceID(owner.ID)
	wsStranger := store.PersonalWorkspaceID(stranger.ID)
	now := time.Now().UTC()

	in := &store.Instance{
		UserID: owner.ID, WorkspaceID: wsOwner, Spec: []byte(`{}`), Status: types.InstanceRunning,
		CreatedAt: now, LastActiveAt: now, ExpiresAt: now.Add(time.Hour),
	}
	if err := raw.CreateInstance(ctx, in); err != nil {
		t.Fatal(err)
	}
	pol := &store.Policy{UserID: owner.ID, WorkspaceID: wsOwner, Name: "p1", Rego: "package calcside.hooks"}
	if err := raw.CreatePolicy(ctx, pol); err != nil {
		t.Fatal(err)
	}
	lp := &store.LLMProvider{UserID: owner.ID, WorkspaceID: wsOwner, Name: "lp1", Source: "contrib/llm-openai", Models: []string{"m"}, Config: json.RawMessage(`{}`)}
	if err := raw.CreateLLMProvider(ctx, lp); err != nil {
		t.Fatal(err)
	}
	sec := &store.Secret{UserID: owner.ID, WorkspaceID: wsOwner, Name: "S1", Ciphertext: []byte("secret-bytes"), AllowedDomains: []string{"api.x.com"}}
	if err := raw.CreateSecret(ctx, sec); err != nil {
		t.Fatal(err)
	}
	app, err := store.NewApplication(wsOwner, owner.ID, "a1", []store.ApplicationSection{{ID: "main", Code: "def main(i): return i"}}, json.RawMessage(`{"ttl_seconds":60}`), nil, nil, now)
	if err != nil {
		t.Fatal(err)
	}
	if err := raw.CreateApplication(ctx, app); err != nil {
		t.Fatal(err)
	}
	mod, err := store.NewModule(wsOwner, owner.ID, "m1", "", map[string][]byte{"u.star": []byte("x = 1")}, now)
	if err != nil {
		t.Fatal(err)
	}
	if err := raw.CreateModule(ctx, mod); err != nil {
		t.Fatal(err)
	}

	spy := &payloadSpyStore{Store: raw}
	dec := New(spy)

	strangerScope, err := cloud.NewTenantScope(wsStranger)
	if err != nil {
		t.Fatal(err)
	}
	strangerActor := service.Actor{
		UserID:          stranger.ID,
		WorkspaceID:     wsStranger,
		ActiveWorkspace: strangerScope,
	}

	assertNotFoundNoRead := func(name string, err error) {
		t.Helper()
		var se *service.Error
		if !errors.As(err, &se) || se.Code != types.ErrCodeNotFound {
			t.Fatalf("%s: got %v want not_found", name, err)
		}
		if n := spy.payloadReads.Load(); n != 0 {
			t.Fatalf("%s: unauthorized access read %d tenant payload rows", name, n)
		}
	}

	_, err = dec.Instance(ctx, strangerActor, in.ID, View)
	assertNotFoundNoRead("Instance", err)
	_, err = dec.Policy(ctx, strangerActor, pol.ID, View)
	assertNotFoundNoRead("Policy", err)
	_, err = dec.LLMProvider(ctx, strangerActor, lp.ID, View)
	assertNotFoundNoRead("LLMProvider", err)
	_, err = dec.Secret(ctx, strangerActor, sec.ID, View)
	assertNotFoundNoRead("Secret", err)
	_, err = dec.Application(ctx, strangerActor, app.ID, View)
	assertNotFoundNoRead("Application", err)
	_, err = dec.Module(ctx, strangerActor, mod.ID, View)
	assertNotFoundNoRead("Module", err)

	// Authorized owner succeeds and reads the scoped row.
	ownerScope, err := cloud.NewTenantScope(wsOwner)
	if err != nil {
		t.Fatal(err)
	}
	ownerActor := service.Actor{
		UserID:          owner.ID,
		WorkspaceID:     wsOwner,
		ActiveWorkspace: ownerScope,
	}
	gotSec, err := dec.Secret(ctx, ownerActor, sec.ID, View)
	if err != nil || gotSec.ID != sec.ID {
		t.Fatalf("owner Secret: %v %+v", err, gotSec)
	}
	if spy.payloadReads.Load() != 1 {
		t.Fatalf("expected 1 scoped payload read for authorized owner, got %d", spy.payloadReads.Load())
	}
}
