package cloud

import (
	"bytes"
	"context"
	"crypto/aes"
	"crypto/cipher"
	"crypto/rand"
	"encoding/base64"
	"errors"
	"fmt"
	"maps"
	"regexp"
)

const (
	// DefaultLocalKeyID is the key version identifier assigned to the single
	// configured local secret key for backward compatibility.
	DefaultLocalKeyID = "local-v1"

	localEnvelopeMagic = "CSK1"
)

var (
	// ErrDecryptFailed indicates ciphertext authentication or decryption failure
	// (wrong tenant scope, wrong AAD, unknown key version, or tampered payload).
	ErrDecryptFailed = errors.New("cloud: decryption failed")

	keyIDRe = regexp.MustCompile(`^[a-zA-Z0-9][a-zA-Z0-9_.:/-]{0,127}$`)
)

// ParseEnvelopeKeyID inspects a ciphertext header and returns the embedded key
// version identifier if it uses the CSK1 local versioned envelope format.
// Legacy unversioned ciphertexts return ("", false, nil).
func ParseEnvelopeKeyID(ciphertext []byte) (keyID string, versioned bool, err error) {
	if len(ciphertext) < len(localEnvelopeMagic) || !bytes.Equal(ciphertext[:len(localEnvelopeMagic)], []byte(localEnvelopeMagic)) {
		return "", false, nil
	}
	if len(ciphertext) < len(localEnvelopeMagic)+2 {
		return "", true, fmt.Errorf("%w: truncated versioned header", ErrDecryptFailed)
	}
	n := int(ciphertext[len(localEnvelopeMagic)])
	if n == 0 || n > 128 || len(ciphertext) < len(localEnvelopeMagic)+1+n {
		return "", true, fmt.Errorf("%w: malformed versioned key id", ErrDecryptFailed)
	}
	id := string(ciphertext[len(localEnvelopeMagic)+1 : len(localEnvelopeMagic)+1+n])
	if !keyIDRe.MatchString(id) {
		return "", true, fmt.Errorf("%w: invalid versioned key id", ErrDecryptFailed)
	}
	return id, true, nil
}

// LocalKeyProvider implements KeyProvider using operator-configured 32-byte
// AES-256-GCM keys identified by versioned key IDs. Ciphertexts bind the
// owning TenantScope, key ID, and caller AAD into authenticated associated data.
type LocalKeyProvider struct {
	activeKeyID string
	legacyKeyID string
	keys        map[string]cipher.AEAD
}

// NewLocalKeyProvider constructs a versioned local KeyProvider from raw 32-byte
// keys. activeKeyID must exist in keys.
func NewLocalKeyProvider(activeKeyID string, rawKeys map[string][]byte) (*LocalKeyProvider, error) {
	if !keyIDRe.MatchString(activeKeyID) {
		return nil, fmt.Errorf("%w: invalid active key id %q", ErrConfig, activeKeyID)
	}
	if len(rawKeys) == 0 {
		return nil, fmt.Errorf("%w: at least one local key is required", ErrConfig)
	}
	if _, ok := rawKeys[activeKeyID]; !ok {
		return nil, fmt.Errorf("%w: active key id %q not present in key set", ErrConfig, activeKeyID)
	}
	aeads := make(map[string]cipher.AEAD, len(rawKeys))
	for id, raw := range rawKeys {
		if !keyIDRe.MatchString(id) {
			return nil, fmt.Errorf("%w: invalid key id %q", ErrConfig, id)
		}
		if len(raw) != 32 {
			return nil, fmt.Errorf("%w: key %q must be 32 bytes, got %d", ErrConfig, id, len(raw))
		}
		block, err := aes.NewCipher(raw)
		if err != nil {
			return nil, fmt.Errorf("%w: init cipher for key %q: %v", ErrConfig, id, err)
		}
		gcm, err := cipher.NewGCM(block)
		if err != nil {
			return nil, fmt.Errorf("%w: init gcm for key %q: %v", ErrConfig, id, err)
		}
		aeads[id] = gcm
	}
	legacyID := DefaultLocalKeyID
	if _, ok := aeads[legacyID]; !ok {
		legacyID = activeKeyID
	}
	return &LocalKeyProvider{
		activeKeyID: activeKeyID,
		legacyKeyID: legacyID,
		keys:        aeads,
	}, nil
}

// NewLocalKeyProviderFromBase64 decodes base64-encoded 32-byte keys into a
// LocalKeyProvider.
func NewLocalKeyProviderFromBase64(activeKeyID string, b64Keys map[string]string) (*LocalKeyProvider, error) {
	raw := make(map[string][]byte, len(b64Keys))
	for id, b64 := range b64Keys {
		k, err := base64.StdEncoding.DecodeString(b64)
		if err != nil {
			return nil, fmt.Errorf("%w: key %q bad base64", ErrConfig, id)
		}
		raw[id] = k
	}
	return NewLocalKeyProvider(activeKeyID, raw)
}

// ActiveKeyID returns the currently active key version used for new Seal calls.
func (p *LocalKeyProvider) ActiveKeyID(ctx context.Context) (string, error) {
	if err := ctx.Err(); err != nil {
		return "", err
	}
	return p.activeKeyID, nil
}

// Seal encrypts plaintext under the active key version, binding scope, key ID,
// and caller aad into the AEAD associated data.
func (p *LocalKeyProvider) Seal(ctx context.Context, scope TenantScope, plaintext, aad []byte) ([]byte, error) {
	if err := ctx.Err(); err != nil {
		return nil, err
	}
	if err := scope.Validate(); err != nil {
		return nil, err
	}
	aead := p.keys[p.activeKeyID]
	nonce := make([]byte, aead.NonceSize())
	if _, err := rand.Read(nonce); err != nil {
		return nil, ErrProvider
	}
	bound := bindKeyProviderAAD(scope, p.activeKeyID, aad)
	headerLen := len(localEnvelopeMagic) + 1 + len(p.activeKeyID)
	out := make([]byte, headerLen+len(nonce), headerLen+len(nonce)+len(plaintext)+aead.Overhead())
	copy(out, localEnvelopeMagic)
	out[len(localEnvelopeMagic)] = byte(len(p.activeKeyID))
	copy(out[len(localEnvelopeMagic)+1:], p.activeKeyID)
	copy(out[headerLen:], nonce)
	return aead.Seal(out, nonce, plaintext, bound), nil
}

// Open decrypts a versioned CSK1 ciphertext after validating scope and matching
// the embedded key version, scope, and caller aad.
func (p *LocalKeyProvider) Open(ctx context.Context, scope TenantScope, ciphertext, aad []byte) ([]byte, error) {
	if err := ctx.Err(); err != nil {
		return nil, err
	}
	if err := scope.Validate(); err != nil {
		return nil, err
	}
	keyID, versioned, err := ParseEnvelopeKeyID(ciphertext)
	if err != nil {
		return nil, err
	}
	if !versioned {
		return nil, fmt.Errorf("%w: unversioned ciphertext requires legacy open", ErrDecryptFailed)
	}
	aead, ok := p.keys[keyID]
	if !ok {
		return nil, fmt.Errorf("%w: unknown key version", ErrDecryptFailed)
	}
	offset := len(localEnvelopeMagic) + 1 + len(keyID)
	n := aead.NonceSize()
	if len(ciphertext) < offset+n+aead.Overhead() {
		return nil, fmt.Errorf("%w: truncated ciphertext", ErrDecryptFailed)
	}
	nonce := ciphertext[offset : offset+n]
	body := ciphertext[offset+n:]
	bound := bindKeyProviderAAD(scope, keyID, aad)
	pt, err := aead.Open(nil, nonce, body, bound)
	if err != nil {
		return nil, ErrDecryptFailed
	}
	return pt, nil
}

// OpenLegacy decrypts a pre-versioning unversioned AES-256-GCM ciphertext
// (`nonce || ciphertext`) using the legacy key ("local-v1") and legacy AAD.
// Versioned CSK1 ciphertexts are rejected so callers cannot downgrade them.
func (p *LocalKeyProvider) OpenLegacy(ctx context.Context, ciphertext, legacyAAD []byte) ([]byte, error) {
	if err := ctx.Err(); err != nil {
		return nil, err
	}
	if _, versioned, err := ParseEnvelopeKeyID(ciphertext); err != nil || versioned {
		return nil, fmt.Errorf("%w: expected legacy unversioned ciphertext", ErrDecryptFailed)
	}
	aead, ok := p.keys[p.legacyKeyID]
	if !ok {
		return nil, fmt.Errorf("%w: legacy key unavailable", ErrDecryptFailed)
	}
	n := aead.NonceSize()
	if len(ciphertext) < n+aead.Overhead() {
		return nil, fmt.Errorf("%w: truncated legacy ciphertext", ErrDecryptFailed)
	}
	pt, err := aead.Open(nil, ciphertext[:n], ciphertext[n:], legacyAAD)
	if err != nil {
		return nil, ErrDecryptFailed
	}
	return pt, nil
}

// KeyIDs returns a snapshot of the loaded key identifiers (for diagnostics/tests).
func (p *LocalKeyProvider) KeyIDs() []string {
	ids := make([]string, 0, len(p.keys))
	for id := range maps.Keys(p.keys) {
		ids = append(ids, id)
	}
	return ids
}

func bindKeyProviderAAD(scope TenantScope, keyID string, callerAAD []byte) []byte {
	prefix := "calcside/kp/v1\x00" + scope.WorkspaceID() + "\x00" + keyID + "\x00"
	out := make([]byte, len(prefix)+len(callerAAD))
	copy(out, prefix)
	copy(out[len(prefix):], callerAAD)
	return out
}
