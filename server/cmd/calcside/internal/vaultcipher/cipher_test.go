package vaultcipher

import (
	"bytes"
	"context"
	"encoding/base64"
	"errors"
	"testing"

	"calcside/internal/cloud"
	"calcside/internal/cloud/cloudtest"
)

func b64Key(fill byte) string {
	b := bytes.Repeat([]byte{fill}, 32)
	return base64.StdEncoding.EncodeToString(b)
}

func testCipher(t *testing.T) *Cipher {
	t.Helper()
	c, err := NewCipher(b64Key(0))
	if err != nil {
		t.Fatal(err)
	}
	return c
}

func TestCipherRoundtrip(t *testing.T) {
	c := testCipher(t)
	ct, err := c.Seal([]byte("s3cr3t"), "usr_1/TOKEN")
	if err != nil {
		t.Fatal(err)
	}
	pt, err := c.Open(ct, "usr_1/TOKEN")
	if err != nil || string(pt) != "s3cr3t" {
		t.Fatalf("roundtrip: %v %q", err, pt)
	}
	// wrong AAD fails
	if _, err := c.Open(ct, "usr_1/OTHER"); err == nil {
		t.Fatal("expected AAD failure")
	}
	if _, err := c.Open(ct, "usr_2/TOKEN"); err == nil {
		t.Fatal("expected AAD failure (other user)")
	}
	// tamper fails
	ct[len(ct)-1] ^= 0xff
	if _, err := c.Open(ct, "usr_1/TOKEN"); err == nil {
		t.Fatal("expected tamper failure")
	}
}

func TestNewCipherBadKey(t *testing.T) {
	if _, err := NewCipher("not base64!!!"); err == nil {
		t.Fatal("expected base64 error")
	}
	if _, err := NewCipher(base64.StdEncoding.EncodeToString(make([]byte, 16))); err == nil {
		t.Fatal("expected length error")
	}
}

func TestLocalKeyProviderConformance(t *testing.T) {
	cloudtest.RunKeyProviderConformance(t, func(t *testing.T) cloud.KeyProvider {
		t.Helper()
		return testCipher(t).Provider()
	})
}

func TestVersionedKeyIDsRotationAndLegacyCompat(t *testing.T) {
	ctx := context.Background()
	wsA, _ := cloud.NewTenantScope("ws_alpha")
	wsB, _ := cloud.NewTenantScope("ws_beta")
	aadA, _ := cloud.TenantAAD(wsA, "secret", "sec_1")
	aadOther, _ := cloud.TenantAAD(wsA, "secret", "sec_2")

	// Phase 1: single local-v1 key produces legacy + versioned ciphertexts.
	k1 := b64Key(0x11)
	k2 := b64Key(0x22)
	c1, err := NewCipher(k1)
	if err != nil {
		t.Fatal(err)
	}
	legacyCT, err := c1.Seal([]byte("legacy-secret"), "usr_1/OLD")
	if err != nil {
		t.Fatal(err)
	}
	if _, versioned, err := cloud.ParseEnvelopeKeyID(legacyCT); err != nil || versioned {
		t.Fatalf("legacy ciphertext unexpectedly versioned: versioned=%v err=%v", versioned, err)
	}

	v1CT, err := c1.SealScoped(ctx, wsA, []byte("v1-secret"), aadA)
	if err != nil {
		t.Fatal(err)
	}
	keyID, versioned, err := cloud.ParseEnvelopeKeyID(v1CT)
	if err != nil || !versioned || keyID != "local-v1" {
		t.Fatalf("v1 header: keyID=%q versioned=%v err=%v", keyID, versioned, err)
	}

	// Phase 2: rotate active key to local-v2 while keeping local-v1 in keyring.
	c2, err := NewCipherWithKeys("local-v2", map[string]string{
		"local-v1": k1,
		"local-v2": k2,
	})
	if err != nil {
		t.Fatal(err)
	}
	activeID, err := c2.ActiveKeyID(ctx)
	if err != nil || activeID != "local-v2" {
		t.Fatalf("ActiveKeyID after rotation: %q err=%v", activeID, err)
	}

	// Old legacy ciphertext remains readable via OpenScoped with legacyAAD.
	ptLegacy, err := c2.OpenScoped(ctx, wsA, legacyCT, aadA, []byte("usr_1/OLD"))
	if err != nil || string(ptLegacy) != "legacy-secret" {
		t.Fatalf("legacy open after rotation: pt=%q err=%v", ptLegacy, err)
	}
	// Wrong legacy AAD fails.
	if _, err := c2.OpenScoped(ctx, wsA, legacyCT, aadA, []byte("usr_1/WRONG")); err == nil {
		t.Fatal("legacy open succeeded with wrong legacy AAD")
	}

	// Old v1 versioned ciphertext remains readable under wsA + aadA.
	ptV1, err := c2.OpenScoped(ctx, wsA, v1CT, aadA, nil)
	if err != nil || string(ptV1) != "v1-secret" {
		t.Fatalf("v1 open after rotation: pt=%q err=%v", ptV1, err)
	}
	// Wrong tenant fails even with valid legacyAAD supplied (no downgrade).
	if _, err := c2.OpenScoped(ctx, wsB, v1CT, aadA, []byte("usr_1/OLD")); err == nil {
		t.Fatal("versioned v1 ciphertext opened under wrong workspace")
	}
	// Wrong resource AAD fails.
	if _, err := c2.OpenScoped(ctx, wsA, v1CT, aadOther, nil); err == nil {
		t.Fatal("versioned v1 ciphertext opened under wrong AAD")
	}

	// New writes use local-v2.
	v2CT, err := c2.SealScoped(ctx, wsA, []byte("v2-secret"), aadA)
	if err != nil {
		t.Fatal(err)
	}
	keyID2, versioned2, err := cloud.ParseEnvelopeKeyID(v2CT)
	if err != nil || !versioned2 || keyID2 != "local-v2" {
		t.Fatalf("v2 header: keyID=%q versioned=%v err=%v", keyID2, versioned2, err)
	}
	ptV2, err := c2.OpenScoped(ctx, wsA, v2CT, aadA, nil)
	if err != nil || string(ptV2) != "v2-secret" {
		t.Fatalf("v2 open: pt=%q err=%v", ptV2, err)
	}
	// Old c1 without local-v2 rejects v2CT cleanly.
	if _, err := c1.OpenScoped(ctx, wsA, v2CT, aadA, nil); !errors.Is(err, cloud.ErrDecryptFailed) {
		t.Fatalf("unknown key version: got %v want ErrDecryptFailed", err)
	}
}
