package storetest

import (
	"context"
	"encoding/json"
	"errors"
	"testing"

	"calcside/internal/store"
)

func extensionConnectionsSuite(t *testing.T, s store.Store) {
	ctx := context.Background()
	c1 := &store.ExtensionConnection{
		WorkspaceID:      "ws_conn_1",
		UserID:           "usr_1",
		Name:             "github-prod",
		ExtensionFamily:  "contrib/github",
		Source:           "contrib/github@0.2.0",
		Sum:              "h1:abc",
		AuthType:         "static",
		Config:           json.RawMessage(`{"base_url":"https://api.github.com"}`),
		EncryptedSecrets: []byte("ciphertext"),
		SecretFields:     []string{"token"},
		AllowedDomains:   []string{"api.github.com"},
	}
	if err := s.CreateExtensionConnection(ctx, c1); err != nil {
		t.Fatalf("create: %v", err)
	}
	if c1.ID == "" {
		t.Fatal("expected generated id")
	}
	// Duplicate name in same workspace conflicts.
	dup := *c1
	dup.ID = ""
	if err := s.CreateExtensionConnection(ctx, &dup); !errors.Is(err, store.ErrConflict) {
		t.Fatalf("expected ErrConflict, got %v", err)
	}
	// Lookup by ID and by name.
	got, err := s.GetExtensionConnection(ctx, c1.ID)
	if err != nil || got.Name != "github-prod" || len(got.SecretFields) != 1 || got.SecretFields[0] != "token" {
		t.Fatalf("get: %+v err=%v", got, err)
	}
	gotByName, err := s.GetExtensionConnectionByName(ctx, "ws_conn_1", "github-prod")
	if err != nil || gotByName.ID != c1.ID {
		t.Fatalf("get by name: %+v err=%v", gotByName, err)
	}
	// List with family filter and workspace isolation.
	c2 := &store.ExtensionConnection{
		WorkspaceID:     "ws_conn_1",
		UserID:          "usr_1",
		Name:            "slack-ops",
		ExtensionFamily: "contrib/slack",
		Source:          "contrib/slack@0.1.0",
		Sum:             "h1:def",
		AuthType:        "static",
		Config:          json.RawMessage(`{}`),
	}
	if err := s.CreateExtensionConnection(ctx, c2); err != nil {
		t.Fatalf("create c2: %v", err)
	}
	all, err := s.ListExtensionConnections(ctx, "ws_conn_1", "")
	if err != nil || len(all) != 2 {
		t.Fatalf("list all: len=%d err=%v", len(all), err)
	}
	ghOnly, err := s.ListExtensionConnections(ctx, "ws_conn_1", "contrib/github")
	if err != nil || len(ghOnly) != 1 || ghOnly[0].ID != c1.ID {
		t.Fatalf("list filtered: %+v err=%v", ghOnly, err)
	}
	otherWS, err := s.ListExtensionConnections(ctx, "ws_conn_other", "")
	if err != nil || len(otherWS) != 0 {
		t.Fatalf("cross-workspace leak: %+v err=%v", otherWS, err)
	}
	// Update.
	got.Config = json.RawMessage(`{"base_url":"https://ghe.example.com/api/v3"}`)
	got.AllowedDomains = []string{"ghe.example.com"}
	if err := s.UpdateExtensionConnection(ctx, got); err != nil {
		t.Fatalf("update: %v", err)
	}
	updated, err := s.GetExtensionConnection(ctx, c1.ID)
	if err != nil || len(updated.AllowedDomains) != 1 || updated.AllowedDomains[0] != "ghe.example.com" {
		t.Fatalf("after update: %+v err=%v", updated, err)
	}
	// Delete.
	if err := s.DeleteExtensionConnection(ctx, c1.ID); err != nil {
		t.Fatalf("delete: %v", err)
	}
	if _, err := s.GetExtensionConnection(ctx, c1.ID); !errors.Is(err, store.ErrNotFound) {
		t.Fatalf("expected ErrNotFound after delete, got %v", err)
	}
}
