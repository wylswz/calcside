package vaultcipher

import (
	"context"
	"crypto/aes"
	"crypto/cipher"
	"crypto/rand"
	"encoding/base64"
	"fmt"

	"calcside/internal/cloud"
)

// Cipher encrypts vault secrets and durable run/interrupt payloads at rest.
// New scoped writes use a versioned cloud.KeyProvider bound to TenantScope and
// stable resource AAD; legacy unversioned rows remain readable via the
// configured local-v1 key for seamless rotation and migration.
type Cipher struct {
	provider cloud.KeyProvider
	legacy   cipher.AEAD
}

// NewCipher builds a Cipher from a single base64-encoded 32-byte key assigned
// key version "local-v1", retaining legacy unversioned decryption support.
func NewCipher(b64 string) (*Cipher, error) {
	key, err := base64.StdEncoding.DecodeString(b64)
	if err != nil {
		return nil, fmt.Errorf("secret key: bad base64: %w", err)
	}
	if len(key) != 32 {
		return nil, fmt.Errorf("secret key: want 32 bytes, got %d", len(key))
	}
	aead, err := newAEAD(key)
	if err != nil {
		return nil, err
	}
	kp, err := cloud.NewLocalKeyProvider(cloud.DefaultLocalKeyID, map[string][]byte{
		cloud.DefaultLocalKeyID: key,
	})
	if err != nil {
		return nil, err
	}
	return &Cipher{provider: kp, legacy: aead}, nil
}

// NewCipherWithKeys builds a versioned local Cipher supporting key rotation
// across multiple named 32-byte base64 keys. If "local-v1" is present, legacy
// unversioned ciphertexts remain readable.
func NewCipherWithKeys(activeKeyID string, b64Keys map[string]string) (*Cipher, error) {
	kp, err := cloud.NewLocalKeyProviderFromBase64(activeKeyID, b64Keys)
	if err != nil {
		return nil, err
	}
	var legacy cipher.AEAD
	if b64, ok := b64Keys[cloud.DefaultLocalKeyID]; ok {
		raw, err := base64.StdEncoding.DecodeString(b64)
		if err == nil && len(raw) == 32 {
			legacy, _ = newAEAD(raw)
		}
	}
	return &Cipher{provider: kp, legacy: legacy}, nil
}

// NewCipherWithProvider builds a Cipher backed by any cloud.KeyProvider (such
// as GCP Cloud KMS), with an optional legacy base64 key for opening historical
// unversioned rows during migration.
func NewCipherWithProvider(kp cloud.KeyProvider, legacyBase64Key string) (*Cipher, error) {
	if kp == nil {
		return nil, fmt.Errorf("secret key provider is required")
	}
	var legacy cipher.AEAD
	if legacyBase64Key != "" {
		raw, err := base64.StdEncoding.DecodeString(legacyBase64Key)
		if err != nil {
			return nil, fmt.Errorf("legacy secret key: bad base64: %w", err)
		}
		if len(raw) != 32 {
			return nil, fmt.Errorf("legacy secret key: want 32 bytes, got %d", len(raw))
		}
		legacy, err = newAEAD(raw)
		if err != nil {
			return nil, err
		}
	}
	return &Cipher{provider: kp, legacy: legacy}, nil
}

func newAEAD(key []byte) (cipher.AEAD, error) {
	block, err := aes.NewCipher(key)
	if err != nil {
		return nil, err
	}
	return cipher.NewGCM(block)
}

// Provider returns the underlying tenant-scoped cloud.KeyProvider.
func (c *Cipher) Provider() cloud.KeyProvider {
	if c == nil {
		return nil
	}
	return c.provider
}

// ActiveKeyID returns the currently active key identifier used for new writes.
func (c *Cipher) ActiveKeyID(ctx context.Context) (string, error) {
	if c == nil || c.provider == nil {
		return "", fmt.Errorf("secrets: key provider unavailable")
	}
	return c.provider.ActiveKeyID(ctx)
}

// SealScoped encrypts plaintext using the versioned cloud.KeyProvider bound to
// scope and caller AAD.
func (c *Cipher) SealScoped(ctx context.Context, scope cloud.TenantScope, plaintext, aad []byte) ([]byte, error) {
	if c == nil || c.provider == nil {
		return nil, fmt.Errorf("secrets: key provider unavailable")
	}
	return c.provider.Seal(ctx, scope, plaintext, aad)
}

// OpenScoped decrypts a ciphertext bound to scope and aad. If sealed is a
// legacy unversioned ciphertext (no versioned envelope header) and legacyAAD
// is non-empty, it falls back to opening with the configured legacy key.
// Versioned ciphertexts NEVER fall back to legacy decryption.
func (c *Cipher) OpenScoped(ctx context.Context, scope cloud.TenantScope, sealed, aad, legacyAAD []byte) ([]byte, error) {
	if c == nil || c.provider == nil {
		return nil, fmt.Errorf("secrets: key provider unavailable")
	}
	if err := scope.Validate(); err != nil {
		return nil, err
	}
	if _, versioned, err := cloud.ParseEnvelopeKeyID(sealed); err != nil {
		return nil, err
	} else if versioned {
		return c.provider.Open(ctx, scope, sealed, aad)
	}
	// Try provider first for non-CSK1 versioned providers (e.g. GCP CSG1).
	if pt, err := c.provider.Open(ctx, scope, sealed, aad); err == nil {
		return pt, nil
	}
	if c.legacy != nil && len(legacyAAD) > 0 {
		return c.openLegacy(sealed, legacyAAD)
	}
	return nil, cloud.ErrDecryptFailed
}

// Seal returns legacy nonce||ciphertext for plaintext under AAD.
// Prefer SealScoped for tenant-scoped versioned encryption.
func (c *Cipher) Seal(plaintext []byte, aad string) ([]byte, error) {
	if c == nil || c.legacy == nil {
		return nil, fmt.Errorf("secrets: legacy seal unavailable")
	}
	nonce := make([]byte, c.legacy.NonceSize())
	if _, err := rand.Read(nonce); err != nil {
		return nil, err
	}
	return c.legacy.Seal(nonce, nonce, plaintext, []byte(aad)), nil
}

// Open decrypts legacy nonce||ciphertext under AAD.
func (c *Cipher) Open(sealed []byte, aad string) ([]byte, error) {
	if c == nil || c.legacy == nil {
		return nil, fmt.Errorf("secrets: legacy open unavailable")
	}
	return c.openLegacy(sealed, []byte(aad))
}

func (c *Cipher) openLegacy(sealed, aad []byte) ([]byte, error) {
	n := c.legacy.NonceSize()
	if len(sealed) < n {
		return nil, fmt.Errorf("secrets: ciphertext too short")
	}
	return c.legacy.Open(nil, sealed[:n], sealed[n:], aad)
}
