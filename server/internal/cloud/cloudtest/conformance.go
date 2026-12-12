// Package cloudtest provides provider-neutral conformance suites for cloud
// resource implementations (ObjectStore, KeyProvider, SecretSource).
package cloudtest

import (
	"bytes"
	"context"
	"errors"
	"strings"
	"testing"
	"time"

	"calcside/internal/cloud"
)

// ClockController allows deterministic time advancement inside conformance tests.
type ClockController struct {
	Now time.Time
}

func (c *ClockController) Current() time.Time { return c.Now }
func (c *ClockController) Advance(d time.Duration) {
	c.Now = c.Now.Add(d)
}

// RunObjectStoreConformance verifies that any ObjectStore implementation
// satisfies tenant isolation, non-guessable keys, TTL expiry, byte/count
// limits, delete semantics, and sanitized error mapping.
func RunObjectStoreConformance(t *testing.T, newStore func(t *testing.T, clk *ClockController, maxBytes int64, maxCount int) cloud.ObjectStore) {
	t.Helper()
	ctx := context.Background()
	wsA, err := cloud.NewTenantScope("ws_alpha")
	if err != nil {
		t.Fatal(err)
	}
	wsB, err := cloud.NewTenantScope("ws_beta")
	if err != nil {
		t.Fatal(err)
	}

	t.Run("put_get_delete_and_random_keys", func(t *testing.T) {
		clk := &ClockController{Now: time.Date(2026, 6, 1, 12, 0, 0, 0, time.UTC)}
		st := newStore(t, clk, 1024, 10)

		r1, err := st.Put(ctx, wsA, cloud.ObjectKindPreview, []byte("<h1>One</h1>"), cloud.PutOptions{
			ContentType: "text/html",
			TTL:         5 * time.Minute,
			Metadata:    map[string]string{"instance": "ins_1"},
		})
		if err != nil {
			t.Fatalf("Put r1: %v", err)
		}
		r2, err := st.Put(ctx, wsA, cloud.ObjectKindPreview, []byte("<h1>Two</h1>"), cloud.PutOptions{
			ContentType: "text/html",
			TTL:         5 * time.Minute,
		})
		if err != nil {
			t.Fatalf("Put r2: %v", err)
		}
		if r1.Key() == r2.Key() || r1.ObjectID() == r2.ObjectID() {
			t.Fatalf("object keys must be unique random identifiers: %q vs %q", r1.Key(), r2.Key())
		}
		if strings.Contains(r1.Key(), "ws_alpha") {
			t.Fatalf("object key must not leak raw workspace id: %q", r1.Key())
		}

		body, meta, err := st.Get(ctx, wsA, r1)
		if err != nil {
			t.Fatalf("Get r1: %v", err)
		}
		if !bytes.Equal(body, []byte("<h1>One</h1>")) || meta.ContentType != "text/html" || meta.Size != 12 || meta.Metadata["instance"] != "ins_1" {
			t.Fatalf("unexpected Get result: body=%q meta=%+v", body, meta)
		}

		if err := st.Delete(ctx, wsA, r1); err != nil {
			t.Fatalf("Delete r1: %v", err)
		}
		if _, _, err := st.Get(ctx, wsA, r1); !errors.Is(err, cloud.ErrNotFound) {
			t.Fatalf("Get after delete: got %v want ErrNotFound", err)
		}
		// Deleting a missing ref is idempotent.
		if err := st.Delete(ctx, wsA, r1); err != nil {
			t.Fatalf("second Delete: %v", err)
		}
	})

	t.Run("wrong_workspace_and_zero_scope_rejected", func(t *testing.T) {
		clk := &ClockController{Now: time.Date(2026, 6, 1, 12, 0, 0, 0, time.UTC)}
		st := newStore(t, clk, 1024, 10)

		refA, err := st.Put(ctx, wsA, cloud.ObjectKindPreview, []byte("secret-a"), cloud.PutOptions{TTL: time.Minute})
		if err != nil {
			t.Fatal(err)
		}
		// Zero scope fails closed.
		if _, err := st.Put(ctx, cloud.TenantScope{}, cloud.ObjectKindPreview, []byte("x"), cloud.PutOptions{}); !errors.Is(err, cloud.ErrInvalidScope) {
			t.Fatalf("Put zero scope: %v", err)
		}
		if _, _, err := st.Get(ctx, cloud.TenantScope{}, refA); !errors.Is(err, cloud.ErrInvalidScope) {
			t.Fatalf("Get zero scope: %v", err)
		}
		if err := st.Delete(ctx, cloud.TenantScope{}, refA); !errors.Is(err, cloud.ErrInvalidScope) {
			t.Fatalf("Delete zero scope: %v", err)
		}
		// Wrong workspace rejected with ErrCrossTenant and cannot delete or read.
		if _, _, err := st.Get(ctx, wsB, refA); !errors.Is(err, cloud.ErrCrossTenant) {
			t.Fatalf("cross-workspace Get: got %v want ErrCrossTenant", err)
		}
		if err := st.Delete(ctx, wsB, refA); !errors.Is(err, cloud.ErrCrossTenant) {
			t.Fatalf("cross-workspace Delete: got %v want ErrCrossTenant", err)
		}
		// Original workspace can still read it.
		if body, _, err := st.Get(ctx, wsA, refA); err != nil || string(body) != "secret-a" {
			t.Fatalf("owner Get after rejected cross-tenant Delete: body=%q err=%v", body, err)
		}
	})

	t.Run("ttl_expiry", func(t *testing.T) {
		clk := &ClockController{Now: time.Date(2026, 6, 1, 12, 0, 0, 0, time.UTC)}
		st := newStore(t, clk, 1024, 10)

		ref, err := st.Put(ctx, wsA, cloud.ObjectKindPreview, []byte("ephemeral"), cloud.PutOptions{TTL: 2 * time.Minute})
		if err != nil {
			t.Fatal(err)
		}
		clk.Advance(time.Minute)
		if _, _, err := st.Get(ctx, wsA, ref); err != nil {
			t.Fatalf("Get before expiry: %v", err)
		}
		clk.Advance(2 * time.Minute)
		if _, _, err := st.Get(ctx, wsA, ref); !errors.Is(err, cloud.ErrExpired) && !errors.Is(err, cloud.ErrNotFound) {
			t.Fatalf("Get after expiry: got %v want ErrExpired or ErrNotFound", err)
		}
	})

	t.Run("byte_and_count_limits", func(t *testing.T) {
		clk := &ClockController{Now: time.Date(2026, 6, 1, 12, 0, 0, 0, time.UTC)}
		st := newStore(t, clk, 32, 2)

		if _, err := st.Put(ctx, wsA, cloud.ObjectKindExport, bytes.Repeat([]byte("a"), 33), cloud.PutOptions{}); !errors.Is(err, cloud.ErrTooLarge) {
			t.Fatalf("oversized body: got %v want ErrTooLarge", err)
		}
		if _, err := st.Put(ctx, wsA, cloud.ObjectKindExport, bytes.Repeat([]byte("a"), 16), cloud.PutOptions{MaxBytes: 8}); !errors.Is(err, cloud.ErrTooLarge) {
			t.Fatalf("per-call MaxBytes exceeded: got %v want ErrTooLarge", err)
		}
		if _, err := st.Put(ctx, wsA, cloud.ObjectKindExport, []byte("1"), cloud.PutOptions{TTL: time.Minute}); err != nil {
			t.Fatal(err)
		}
		if _, err := st.Put(ctx, wsB, cloud.ObjectKindExport, []byte("2"), cloud.PutOptions{TTL: time.Minute}); err != nil {
			t.Fatal(err)
		}
		if _, err := st.Put(ctx, wsA, cloud.ObjectKindExport, []byte("3"), cloud.PutOptions{TTL: time.Minute}); !errors.Is(err, cloud.ErrTooLarge) {
			t.Fatalf("count limit exceeded: got %v want ErrTooLarge", err)
		}
		// Once prior objects expire, new writes succeed without manual cleanup.
		clk.Advance(2 * time.Minute)
		if _, err := st.Put(ctx, wsA, cloud.ObjectKindExport, []byte("4"), cloud.PutOptions{TTL: time.Minute}); err != nil {
			t.Fatalf("write after expiry failed: %v", err)
		}
	})
}

// RunKeyProviderConformance verifies tenant scope binding, AAD enforcement,
// tampering rejection, and zero-scope failure for any KeyProvider.
func RunKeyProviderConformance(t *testing.T, newProvider func(t *testing.T) cloud.KeyProvider) {
	t.Helper()
	ctx := context.Background()
	wsA, err := cloud.NewTenantScope("ws_alpha")
	if err != nil {
		t.Fatal(err)
	}
	wsB, err := cloud.NewTenantScope("ws_beta")
	if err != nil {
		t.Fatal(err)
	}
	aad1, err := cloud.TenantAAD(wsA, "secret", "sec_1")
	if err != nil {
		t.Fatal(err)
	}
	aad2, err := cloud.TenantAAD(wsA, "secret", "sec_2")
	if err != nil {
		t.Fatal(err)
	}

	t.Run("roundtrip_and_isolation", func(t *testing.T) {
		kp := newProvider(t)
		keyID, err := kp.ActiveKeyID(ctx)
		if err != nil || keyID == "" {
			t.Fatalf("ActiveKeyID: id=%q err=%v", keyID, err)
		}
		if _, err := kp.Seal(ctx, cloud.TenantScope{}, []byte("x"), aad1); !errors.Is(err, cloud.ErrInvalidScope) {
			t.Fatalf("Seal zero scope: got %v want ErrInvalidScope", err)
		}
		ct, err := kp.Seal(ctx, wsA, []byte("top-secret"), aad1)
		if err != nil {
			t.Fatalf("Seal: %v", err)
		}
		if bytes.Contains(ct, []byte("top-secret")) {
			t.Fatal("ciphertext contains plaintext")
		}
		pt, err := kp.Open(ctx, wsA, ct, aad1)
		if err != nil || string(pt) != "top-secret" {
			t.Fatalf("Open: pt=%q err=%v", pt, err)
		}
		// Wrong tenant scope fails even with identical caller AAD.
		if _, err := kp.Open(ctx, wsB, ct, aad1); err == nil {
			t.Fatal("Open succeeded under wrong workspace scope")
		}
		// Zero scope fails closed.
		if _, err := kp.Open(ctx, cloud.TenantScope{}, ct, aad1); !errors.Is(err, cloud.ErrInvalidScope) {
			t.Fatalf("Open zero scope: got %v want ErrInvalidScope", err)
		}
		// Wrong resource AAD fails.
		if _, err := kp.Open(ctx, wsA, ct, aad2); err == nil {
			t.Fatal("Open succeeded under wrong AAD")
		}
		// Tampered ciphertext fails.
		tampered := append([]byte(nil), ct...)
		tampered[len(tampered)-1] ^= 0xff
		if _, err := kp.Open(ctx, wsA, tampered, aad1); err == nil {
			t.Fatal("Open succeeded on tampered ciphertext")
		}
	})
}

// RunSecretSourceConformance verifies separate operator/tenant resolution and
// wrong-workspace rejection for any SecretSource.
func RunSecretSourceConformance(t *testing.T, setup func(t *testing.T, wsA cloud.TenantScope, tenantRef cloud.TenantSecretRef, tenantVal []byte, opRef cloud.OperatorSecretRef, opVal []byte) cloud.SecretSource) {
	t.Helper()
	ctx := context.Background()
	wsA, _ := cloud.NewTenantScope("ws_alpha")
	wsB, _ := cloud.NewTenantScope("ws_beta")
	tRef, err := cloud.NewTenantSecretRef(wsA, "sec_123", "API_TOKEN")
	if err != nil {
		t.Fatal(err)
	}
	opRef, err := cloud.NewOperatorSecretRef("worker_shared_key")
	if err != nil {
		t.Fatal(err)
	}

	src := setup(t, wsA, tRef, []byte("tenant-val"), opRef, []byte("operator-val"))

	gotOp, err := src.ResolveOperator(ctx, opRef)
	if err != nil || string(gotOp) != "operator-val" {
		t.Fatalf("ResolveOperator: val=%q err=%v", gotOp, err)
	}
	if _, err := src.ResolveOperator(ctx, cloud.OperatorSecretRef{}); !errors.Is(err, cloud.ErrInvalidRef) {
		t.Fatalf("ResolveOperator zero ref: got %v want ErrInvalidRef", err)
	}

	gotTen, err := src.ResolveTenant(ctx, wsA, tRef)
	if err != nil || string(gotTen) != "tenant-val" {
		t.Fatalf("ResolveTenant: val=%q err=%v", gotTen, err)
	}
	// Wrong workspace fails closed before touching backend.
	if _, err := src.ResolveTenant(ctx, wsB, tRef); !errors.Is(err, cloud.ErrCrossTenant) {
		t.Fatalf("ResolveTenant wrong workspace: got %v want ErrCrossTenant", err)
	}
	// Zero scope fails closed.
	if _, err := src.ResolveTenant(ctx, cloud.TenantScope{}, tRef); !errors.Is(err, cloud.ErrInvalidScope) {
		t.Fatalf("ResolveTenant zero scope: got %v want ErrInvalidScope", err)
	}
	// Tenant secret with same logical name as operator secret cannot read operator secret.
	opImpersonator, err := cloud.NewTenantSecretRef(wsA, "worker_shared_key", "worker_shared_key")
	if err != nil {
		t.Fatal(err)
	}
	if _, err := src.ResolveTenant(ctx, wsA, opImpersonator); !errors.Is(err, cloud.ErrNotFound) {
		t.Fatalf("tenant impersonating operator secret: got %v want ErrNotFound", err)
	}
}
