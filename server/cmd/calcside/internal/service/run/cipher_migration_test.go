package run

import (
	"context"
	"encoding/base64"
	"testing"

	"calcside/cmd/calcside/internal/vaultcipher"
	"calcside/internal/cloud"
)

func TestRunScopedVersionedCipherAndLegacyFallback(t *testing.T) {
	ctx := context.Background()
	c, err := vaultcipher.NewCipher(base64.StdEncoding.EncodeToString([]byte("0123456789abcdef0123456789abcdef")))
	if err != nil {
		t.Fatal(err)
	}
	s := &Service{o: Options{Cipher: c}}

	// 1. New writes produce versioned tenant-scoped envelopes (CSK1).
	ct, err := s.sealScopedOK(ctx, "ws_alpha", "interrupt-event", "int_123", []byte(`{"ok":true}`))
	if err != nil {
		t.Fatal(err)
	}
	keyID, versioned, err := cloud.ParseEnvelopeKeyID(ct)
	if err != nil || !versioned || keyID != cloud.DefaultLocalKeyID {
		t.Fatalf("expected versioned envelope, got keyID=%q versioned=%v err=%v", keyID, versioned, err)
	}

	// Opening in owning workspace succeeds.
	pt, err := s.openScoped(ctx, "ws_alpha", "interrupt-event", "int_123", "interrupt-event:int_123", ct)
	if err != nil || string(pt) != `{"ok":true}` {
		t.Fatalf("owning open failed: pt=%q err=%v", pt, err)
	}

	// Opening in wrong workspace MUST fail (never falls back to legacy!).
	if _, err := s.openScoped(ctx, "ws_beta", "interrupt-event", "int_123", "interrupt-event:int_123", ct); err == nil {
		t.Fatal("wrong-workspace open succeeded on versioned ciphertext")
	}

	// 2. Legacy unversioned ciphertexts (written before versioned envelopes) still open compatibly.
	legacyCT, err := c.Seal([]byte(`{"legacy":1}`), "run:run_old1")
	if err != nil {
		t.Fatal(err)
	}
	pt, err = s.openScoped(ctx, "ws_alpha", "run-output", "run_old1", "run:run_old1", legacyCT)
	if err != nil || string(pt) != `{"legacy":1}` {
		t.Fatalf("legacy open failed: pt=%q err=%v", pt, err)
	}
}
