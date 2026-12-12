package auth

import (
	"context"
	"errors"
	"net/http/httptest"
	"testing"

	_ "calcside/cmd/calcside/internal/gormstore"
	"calcside/internal/store"
	"calcside/internal/store/storetest"
	"calcside/internal/types"
)

func TestWorkspaceHint(t *testing.T) {
	t.Run("query_only", func(t *testing.T) {
		r := httptest.NewRequest("GET", "/api/v1/instances?workspace=ws_1", nil)
		got, err := WorkspaceHint(r)
		if err != nil || got != "ws_1" {
			t.Fatalf("got=(%q,%v) want=(ws_1,nil)", got, err)
		}
	})
	t.Run("header_only", func(t *testing.T) {
		r := httptest.NewRequest("GET", "/api/v1/instances", nil)
		r.Header.Set("X-Calcside-Workspace", "ws_2")
		got, err := WorkspaceHint(r)
		if err != nil || got != "ws_2" {
			t.Fatalf("got=(%q,%v) want=(ws_2,nil)", got, err)
		}
	})
	t.Run("matching_query_and_header", func(t *testing.T) {
		r := httptest.NewRequest("GET", "/api/v1/instances?workspace=ws_3", nil)
		r.Header.Set("X-Calcside-Workspace", "ws_3")
		got, err := WorkspaceHint(r)
		if err != nil || got != "ws_3" {
			t.Fatalf("got=(%q,%v) want=(ws_3,nil)", got, err)
		}
	})
	t.Run("conflicting_query_and_header_fails_closed", func(t *testing.T) {
		r := httptest.NewRequest("GET", "/api/v1/instances?workspace=ws_1", nil)
		r.Header.Set("X-Calcside-Workspace", "ws_2")
		if _, err := WorkspaceHint(r); !errors.Is(err, ErrWorkspaceNotFound) {
			t.Fatalf("expected ErrWorkspaceNotFound, got %v", err)
		}
	})
}

func TestResolveActiveWorkspace(t *testing.T) {
	ctx := context.Background()
	st, err := store.Open(ctx, "sqlite", storetest.SQLite(t))
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { st.Close() })

	u1, err := st.UpsertUserByEmail(ctx, "u1@example.com", "U1", "")
	if err != nil {
		t.Fatal(err)
	}
	u2, err := st.UpsertUserByEmail(ctx, "u2@example.com", "U2", "")
	if err != nil {
		t.Fatal(err)
	}
	teamWS := &store.Workspace{ID: "ws_team", Name: "Team"}
	if err := st.CreateWorkspace(ctx, teamWS); err != nil {
		t.Fatal(err)
	}
	if err := st.AddMember(ctx, &store.Member{WorkspaceID: teamWS.ID, UserID: u1.ID, Role: store.RoleEditor}); err != nil {
		t.Fatal(err)
	}
	foreignWS := &store.Workspace{ID: "ws_foreign", Name: "Foreign"}
	if err := st.CreateWorkspace(ctx, foreignWS); err != nil {
		t.Fatal(err)
	}
	if err := st.AddMember(ctx, &store.Member{WorkspaceID: foreignWS.ID, UserID: u2.ID, Role: store.RoleOwner}); err != nil {
		t.Fatal(err)
	}

	svc := NewService(st, false)
	t.Cleanup(svc.Close)

	// Session defaults to personal workspace when no hint is provided.
	sessP := &Principal{User: u1, Kind: types.AuthSession}
	if err := svc.ResolveActiveWorkspace(ctx, sessP, ""); err != nil || sessP.ActiveWorkspace.WorkspaceID() != store.PersonalWorkspaceID(u1.ID) {
		t.Fatalf("default personal scope: scope=%q err=%v", sessP.ActiveWorkspace.WorkspaceID(), err)
	}

	// Session switches to a workspace where user is a member.
	if err := svc.ResolveActiveWorkspace(ctx, sessP, teamWS.ID); err != nil || sessP.ActiveWorkspace.WorkspaceID() != teamWS.ID {
		t.Fatalf("member switch: scope=%q err=%v", sessP.ActiveWorkspace.WorkspaceID(), err)
	}

	// Session requesting a non-member workspace fails with ErrWorkspaceNotFound.
	if err := svc.ResolveActiveWorkspace(ctx, sessP, foreignWS.ID); !errors.Is(err, ErrWorkspaceNotFound) {
		t.Fatalf("non-member switch: got %v want ErrWorkspaceNotFound", err)
	}

	// API key is bound to its fixed workspace and rejects foreign hints with ErrWorkspaceForbidden.
	keyP := &Principal{
		User:           u1,
		Kind:           types.AuthAPIKey,
		KeyID:          "key_1",
		KeyWorkspaceID: teamWS.ID,
	}
	if err := svc.ResolveActiveWorkspace(ctx, keyP, ""); err != nil || keyP.ActiveWorkspace.WorkspaceID() != teamWS.ID {
		t.Fatalf("key default scope: scope=%q err=%v", keyP.ActiveWorkspace.WorkspaceID(), err)
	}
	if err := svc.ResolveActiveWorkspace(ctx, keyP, teamWS.ID); err != nil || keyP.ActiveWorkspace.WorkspaceID() != teamWS.ID {
		t.Fatalf("key matching scope: scope=%q err=%v", keyP.ActiveWorkspace.WorkspaceID(), err)
	}
	if err := svc.ResolveActiveWorkspace(ctx, keyP, store.PersonalWorkspaceID(u1.ID)); !errors.Is(err, ErrWorkspaceForbidden) {
		t.Fatalf("key foreign scope: got %v want ErrWorkspaceForbidden", err)
	}
}
