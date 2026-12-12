package gcp

import (
	"bytes"
	"context"
	"crypto/aes"
	"crypto/cipher"
	"crypto/rand"
	"encoding/base64"
	"encoding/binary"
	"encoding/json"
	"fmt"
	"io"
	"net/http"

	"calcside/internal/cloud"
)

const kmsEnvelopeMagic = "CSG1"

// KMSClient is the narrow interface for Cloud KMS encrypt/decrypt operations.
type KMSClient interface {
	Encrypt(ctx context.Context, keyName string, plaintext, aad []byte) (keyVersion string, ciphertext []byte, err error)
	Decrypt(ctx context.Context, keyName string, ciphertext, aad []byte) (plaintext []byte, err error)
	PrimaryKeyVersion(ctx context.Context, keyName string) (string, error)
}

// KMSKeyProviderOptions configures Cloud KMS envelope encryption.
type KMSKeyProviderOptions struct {
	KeyName string
	// Client overrides the default ADC HTTP client (primarily for tests).
	Client KMSClient
}

// KMSKeyProvider implements cloud.KeyProvider using Cloud KMS envelope
// encryption: each Seal generates a fresh 256-bit DEK, wraps it via Cloud KMS
// with tenant-bound AAD, encrypts the payload with AES-256-GCM, and never
// exposes KMS key material to the application.
type KMSKeyProvider struct {
	keyName string
	client  KMSClient
}

// NewKMSKeyProvider validates key configuration, rejects static keys when
// initializing ADC, and returns a KMS-backed cloud.KeyProvider.
func NewKMSKeyProvider(ctx context.Context, opts KMSKeyProviderOptions) (*KMSKeyProvider, error) {
	cfg := cloud.ProviderConfig{
		KeyProvider:   cloud.ProviderGCP,
		GCPKMSKeyName: opts.KeyName,
	}
	if err := cfg.NormalizeAndValidate(); err != nil {
		return nil, err
	}
	client := opts.Client
	if client == nil {
		hc, err := NewADCHTTPClient(ctx, "https://www.googleapis.com/auth/cloudkms")
		if err != nil {
			return nil, err
		}
		client = &httpKMSClient{
			httpClient: hc,
			baseURL:    "https://cloudkms.googleapis.com/v1",
		}
	}
	return &KMSKeyProvider{
		keyName: opts.KeyName,
		client:  client,
	}, nil
}

func (p *KMSKeyProvider) ActiveKeyID(ctx context.Context) (string, error) {
	if err := ctx.Err(); err != nil {
		return "", err
	}
	v, err := p.client.PrimaryKeyVersion(ctx, p.keyName)
	if err != nil || v == "" {
		return "", cloud.ErrProvider
	}
	return v, nil
}

func (p *KMSKeyProvider) Seal(ctx context.Context, scope cloud.TenantScope, plaintext, aad []byte) ([]byte, error) {
	if err := ctx.Err(); err != nil {
		return nil, err
	}
	if err := scope.Validate(); err != nil {
		return nil, err
	}
	dek := make([]byte, 32)
	if _, err := rand.Read(dek); err != nil {
		return nil, cloud.ErrProvider
	}
	defer clear(dek)

	dekAAD := kmsDEKAAD(scope, aad)
	keyVersion, wrappedDEK, err := p.client.Encrypt(ctx, p.keyName, dek, dekAAD)
	if err != nil || keyVersion == "" || len(keyVersion) > 512 || len(wrappedDEK) == 0 || len(wrappedDEK) > 4096 {
		return nil, cloud.ErrProvider
	}

	block, err := aes.NewCipher(dek)
	if err != nil {
		return nil, cloud.ErrProvider
	}
	gcm, err := cipher.NewGCM(block)
	if err != nil {
		return nil, cloud.ErrProvider
	}
	nonce := make([]byte, gcm.NonceSize())
	if _, err := rand.Read(nonce); err != nil {
		return nil, cloud.ErrProvider
	}
	bodyAAD := kmsBodyAAD(scope, keyVersion, aad)
	sealedBody := gcm.Seal(nil, nonce, plaintext, bodyAAD)

	// Layout: "CSG1" || uint16(len(keyVersion)) || keyVersion || uint16(len(wrappedDEK)) || wrappedDEK || nonce || sealedBody
	total := len(kmsEnvelopeMagic) + 2 + len(keyVersion) + 2 + len(wrappedDEK) + len(nonce) + len(sealedBody)
	out := make([]byte, 0, total)
	out = append(out, kmsEnvelopeMagic...)
	out = binary.BigEndian.AppendUint16(out, uint16(len(keyVersion)))
	out = append(out, keyVersion...)
	out = binary.BigEndian.AppendUint16(out, uint16(len(wrappedDEK)))
	out = append(out, wrappedDEK...)
	out = append(out, nonce...)
	out = append(out, sealedBody...)
	return out, nil
}

func (p *KMSKeyProvider) Open(ctx context.Context, scope cloud.TenantScope, ciphertext, aad []byte) ([]byte, error) {
	if err := ctx.Err(); err != nil {
		return nil, err
	}
	if err := scope.Validate(); err != nil {
		return nil, err
	}
	if len(ciphertext) < len(kmsEnvelopeMagic)+4 || !bytes.Equal(ciphertext[:len(kmsEnvelopeMagic)], []byte(kmsEnvelopeMagic)) {
		return nil, cloud.ErrDecryptFailed
	}
	pos := len(kmsEnvelopeMagic)
	verLen := int(binary.BigEndian.Uint16(ciphertext[pos : pos+2]))
	pos += 2
	if verLen == 0 || pos+verLen+2 > len(ciphertext) {
		return nil, cloud.ErrDecryptFailed
	}
	keyVersion := string(ciphertext[pos : pos+verLen])
	pos += verLen

	dekLen := int(binary.BigEndian.Uint16(ciphertext[pos : pos+2]))
	pos += 2
	if dekLen == 0 || pos+dekLen > len(ciphertext) {
		return nil, cloud.ErrDecryptFailed
	}
	wrappedDEK := ciphertext[pos : pos+dekLen]
	pos += dekLen

	dekAAD := kmsDEKAAD(scope, aad)
	dek, err := p.client.Decrypt(ctx, p.keyName, wrappedDEK, dekAAD)
	if err != nil || len(dek) != 32 {
		return nil, cloud.ErrDecryptFailed
	}
	defer clear(dek)

	block, err := aes.NewCipher(dek)
	if err != nil {
		return nil, cloud.ErrDecryptFailed
	}
	gcm, err := cipher.NewGCM(block)
	if err != nil {
		return nil, cloud.ErrDecryptFailed
	}
	n := gcm.NonceSize()
	if len(ciphertext)-pos < n+gcm.Overhead() {
		return nil, cloud.ErrDecryptFailed
	}
	nonce := ciphertext[pos : pos+n]
	body := ciphertext[pos+n:]
	pt, err := gcm.Open(nil, nonce, body, kmsBodyAAD(scope, keyVersion, aad))
	if err != nil {
		return nil, cloud.ErrDecryptFailed
	}
	return pt, nil
}

func kmsDEKAAD(scope cloud.TenantScope, callerAAD []byte) []byte {
	prefix := "calcside/kms-dek/v1\x00" + scope.WorkspaceID() + "\x00"
	out := make([]byte, len(prefix)+len(callerAAD))
	copy(out, prefix)
	copy(out[len(prefix):], callerAAD)
	return out
}

func kmsBodyAAD(scope cloud.TenantScope, keyVersion string, callerAAD []byte) []byte {
	prefix := "calcside/kms-body/v1\x00" + scope.WorkspaceID() + "\x00" + keyVersion + "\x00"
	out := make([]byte, len(prefix)+len(callerAAD))
	copy(out, prefix)
	copy(out[len(prefix):], callerAAD)
	return out
}

type httpKMSClient struct {
	httpClient *http.Client
	baseURL    string
}

func (c *httpKMSClient) Encrypt(ctx context.Context, keyName string, plaintext, aad []byte) (string, []byte, error) {
	payload, err := json.Marshal(map[string]string{
		"plaintext":                   base64.StdEncoding.EncodeToString(plaintext),
		"additionalAuthenticatedData": base64.StdEncoding.EncodeToString(aad),
	})
	if err != nil {
		return "", nil, cloud.ErrProvider
	}
	req, err := http.NewRequestWithContext(ctx, http.MethodPost, c.baseURL+"/"+keyName+":encrypt", bytes.NewReader(payload))
	if err != nil {
		return "", nil, cloud.ErrProvider
	}
	req.Header.Set("Content-Type", "application/json")
	resp, err := c.httpClient.Do(req)
	if err != nil {
		return "", nil, cloud.ErrProvider
	}
	defer resp.Body.Close()
	if resp.StatusCode < 200 || resp.StatusCode >= 300 {
		return "", nil, cloud.ErrProvider
	}
	var doc struct {
		Name       string `json:"name"`
		Ciphertext string `json:"ciphertext"`
	}
	if err := json.NewDecoder(io.LimitReader(resp.Body, 64<<10)).Decode(&doc); err != nil {
		return "", nil, cloud.ErrProvider
	}
	ct, err := base64.StdEncoding.DecodeString(doc.Ciphertext)
	if err != nil {
		return "", nil, cloud.ErrProvider
	}
	return doc.Name, ct, nil
}

func (c *httpKMSClient) Decrypt(ctx context.Context, keyName string, ciphertext, aad []byte) ([]byte, error) {
	payload, err := json.Marshal(map[string]string{
		"ciphertext":                  base64.StdEncoding.EncodeToString(ciphertext),
		"additionalAuthenticatedData": base64.StdEncoding.EncodeToString(aad),
	})
	if err != nil {
		return nil, cloud.ErrProvider
	}
	req, err := http.NewRequestWithContext(ctx, http.MethodPost, c.baseURL+"/"+keyName+":decrypt", bytes.NewReader(payload))
	if err != nil {
		return nil, cloud.ErrProvider
	}
	req.Header.Set("Content-Type", "application/json")
	resp, err := c.httpClient.Do(req)
	if err != nil {
		return nil, cloud.ErrProvider
	}
	defer resp.Body.Close()
	if resp.StatusCode < 200 || resp.StatusCode >= 300 {
		return nil, cloud.ErrDecryptFailed
	}
	var doc struct {
		Plaintext string `json:"plaintext"`
	}
	if err := json.NewDecoder(io.LimitReader(resp.Body, 64<<10)).Decode(&doc); err != nil {
		return nil, cloud.ErrDecryptFailed
	}
	return base64.StdEncoding.DecodeString(doc.Plaintext)
}

func (c *httpKMSClient) PrimaryKeyVersion(ctx context.Context, keyName string) (string, error) {
	req, err := http.NewRequestWithContext(ctx, http.MethodGet, c.baseURL+"/"+keyName, nil)
	if err != nil {
		return "", cloud.ErrProvider
	}
	resp, err := c.httpClient.Do(req)
	if err != nil {
		return "", cloud.ErrProvider
	}
	defer resp.Body.Close()
	if resp.StatusCode < 200 || resp.StatusCode >= 300 {
		return "", cloud.ErrProvider
	}
	var doc struct {
		Primary struct {
			Name string `json:"name"`
		} `json:"primary"`
	}
	if err := json.NewDecoder(io.LimitReader(resp.Body, 64<<10)).Decode(&doc); err != nil {
		return "", cloud.ErrProvider
	}
	if doc.Primary.Name == "" {
		return "", fmt.Errorf("%w: no primary key version", cloud.ErrProvider)
	}
	return doc.Primary.Name, nil
}
