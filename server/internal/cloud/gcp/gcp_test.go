package gcp_test

import (
	"bytes"
	"context"
	"crypto/aes"
	"crypto/cipher"
	"crypto/rand"
	"errors"
	"fmt"
	"maps"
	"os"
	"path/filepath"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"calcside/internal/cloud"
	"calcside/internal/cloud/cloudtest"
	"calcside/internal/cloud/gcp"
)

type fakeGCSObject struct {
	body        []byte
	contentType string
	metadata    map[string]string
	createdAt   time.Time
}

type fakeGCSClient struct {
	mu      sync.Mutex
	objects map[string]fakeGCSObject
	calls   atomic.Int64
	failErr error
}

func newFakeGCSClient() *fakeGCSClient {
	return &fakeGCSClient{objects: make(map[string]fakeGCSObject)}
}

func (f *fakeGCSClient) PutObject(_ context.Context, bucket, name, contentType string, metadata map[string]string, body []byte) error {
	f.calls.Add(1)
	if f.failErr != nil {
		return f.failErr
	}
	f.mu.Lock()
	defer f.mu.Unlock()
	f.objects[bucket+"/"+name] = fakeGCSObject{
		body:        append([]byte(nil), body...),
		contentType: contentType,
		metadata:    maps.Clone(metadata),
		createdAt:   time.Now().UTC(),
	}
	return nil
}

func (f *fakeGCSClient) GetObject(_ context.Context, bucket, name string, maxBytes int64) ([]byte, string, map[string]string, time.Time, error) {
	f.calls.Add(1)
	if f.failErr != nil {
		return nil, "", nil, time.Time{}, f.failErr
	}
	f.mu.Lock()
	defer f.mu.Unlock()
	obj, ok := f.objects[bucket+"/"+name]
	if !ok {
		return nil, "", nil, time.Time{}, cloud.ErrNotFound
	}
	if int64(len(obj.body)) > maxBytes {
		return nil, "", nil, time.Time{}, cloud.ErrTooLarge
	}
	return append([]byte(nil), obj.body...), obj.contentType, maps.Clone(obj.metadata), obj.createdAt, nil
}

func (f *fakeGCSClient) DeleteObject(_ context.Context, bucket, name string) error {
	f.calls.Add(1)
	if f.failErr != nil {
		return f.failErr
	}
	f.mu.Lock()
	defer f.mu.Unlock()
	if _, ok := f.objects[bucket+"/"+name]; !ok {
		return cloud.ErrNotFound
	}
	delete(f.objects, bucket+"/"+name)
	return nil
}

func (f *fakeGCSClient) CheckBucket(_ context.Context, _ string) error {
	f.calls.Add(1)
	return f.failErr
}

type fakeKMSClient struct {
	mu      sync.Mutex
	active  string
	keys    map[string]cipher.AEAD
	failErr error
}

func newFakeKMSClient(t *testing.T) *fakeKMSClient {
	t.Helper()
	mk := func(fill byte) cipher.AEAD {
		b, err := aes.NewCipher(bytes.Repeat([]byte{fill}, 32))
		if err != nil {
			t.Fatal(err)
		}
		g, err := cipher.NewGCM(b)
		if err != nil {
			t.Fatal(err)
		}
		return g
	}
	return &fakeKMSClient{
		active: "projects/p/locations/l/keyRings/r/cryptoKeys/k/cryptoKeyVersions/1",
		keys: map[string]cipher.AEAD{
			"projects/p/locations/l/keyRings/r/cryptoKeys/k/cryptoKeyVersions/1": mk(0x31),
			"projects/p/locations/l/keyRings/r/cryptoKeys/k/cryptoKeyVersions/2": mk(0x32),
		},
	}
}

func (f *fakeKMSClient) PrimaryKeyVersion(_ context.Context, _ string) (string, error) {
	if f.failErr != nil {
		return "", f.failErr
	}
	f.mu.Lock()
	defer f.mu.Unlock()
	return f.active, nil
}

func (f *fakeKMSClient) Encrypt(_ context.Context, _ string, plaintext, aad []byte) (string, []byte, error) {
	if f.failErr != nil {
		return "", nil, f.failErr
	}
	f.mu.Lock()
	ver := f.active
	aead := f.keys[ver]
	f.mu.Unlock()
	nonce := make([]byte, aead.NonceSize())
	_, _ = rand.Read(nonce)
	out := append([]byte(ver+"\x00"), nonce...)
	out = aead.Seal(out, nonce, plaintext, aad)
	return ver, out, nil
}

func (f *fakeKMSClient) Decrypt(_ context.Context, _ string, ciphertext, aad []byte) ([]byte, error) {
	if f.failErr != nil {
		return nil, f.failErr
	}
	idx := bytes.IndexByte(ciphertext, 0)
	if idx <= 0 {
		return nil, errors.New("bad kms ct")
	}
	ver := string(ciphertext[:idx])
	rest := ciphertext[idx+1:]
	f.mu.Lock()
	aead, ok := f.keys[ver]
	f.mu.Unlock()
	if !ok {
		return nil, errors.New("unknown kms version")
	}
	n := aead.NonceSize()
	if len(rest) < n {
		return nil, errors.New("short kms ct")
	}
	return aead.Open(nil, rest[:n], rest[n:], aad)
}

type fakeSecretManagerClient struct {
	mu      sync.Mutex
	secrets map[string][]byte
	calls   atomic.Int64
	failErr error
}

func newFakeSecretManagerClient() *fakeSecretManagerClient {
	return &fakeSecretManagerClient{secrets: make(map[string][]byte)}
}

func (f *fakeSecretManagerClient) AccessLatest(_ context.Context, project, secretID string) ([]byte, error) {
	f.calls.Add(1)
	if f.failErr != nil {
		return nil, f.failErr
	}
	f.mu.Lock()
	defer f.mu.Unlock()
	v, ok := f.secrets[project+"/"+secretID]
	if !ok {
		return nil, cloud.ErrNotFound
	}
	return append([]byte(nil), v...), nil
}

func TestGCPObjectStoreConformanceAndZeroBackendCrossTenantCalls(t *testing.T) {
	t.Setenv("GOOGLE_APPLICATION_CREDENTIALS", "")
	cloudtest.RunObjectStoreConformance(t, func(t *testing.T, clk *cloudtest.ClockController, maxBytes int64, maxCount int) cloud.ObjectStore {
		t.Helper()
		st, err := gcp.NewObjectStore(context.Background(), gcp.ObjectStoreOptions{
			Bucket:   "calcside-test-bucket",
			MaxBytes: maxBytes,
			MaxCount: maxCount,
			Now:      clk.Current,
			Client:   newFakeGCSClient(),
		})
		if err != nil {
			t.Fatal(err)
		}
		return st
	})

	// Prove wrong-workspace refs are rejected BEFORE calling GCS, and raw
	// bucket errors are sanitized.
	ctx := context.Background()
	wsA, _ := cloud.NewTenantScope("ws_alpha")
	wsB, _ := cloud.NewTenantScope("ws_beta")
	fc := newFakeGCSClient()
	st, err := gcp.NewObjectStore(ctx, gcp.ObjectStoreOptions{
		Bucket: "calcside-prod-secret-bucket",
		Client: fc,
	})
	if err != nil {
		t.Fatal(err)
	}
	refA, err := st.Put(ctx, wsA, cloud.ObjectKindPreview, []byte("hello"), cloud.PutOptions{TTL: time.Minute})
	if err != nil {
		t.Fatal(err)
	}
	callsBefore := fc.calls.Load()
	if _, _, err := st.Get(ctx, wsB, refA); !errors.Is(err, cloud.ErrCrossTenant) {
		t.Fatalf("cross-tenant Get: got %v want ErrCrossTenant", err)
	}
	if err := st.Delete(ctx, wsB, refA); !errors.Is(err, cloud.ErrCrossTenant) {
		t.Fatalf("cross-tenant Delete: got %v want ErrCrossTenant", err)
	}
	if fc.calls.Load() != callsBefore {
		t.Fatalf("wrong-workspace call touched GCS backend (%d -> %d)", callsBefore, fc.calls.Load())
	}

	fc.failErr = fmt.Errorf("googleapi: Error 500 on bucket calcside-prod-secret-bucket with bearer tok_secret")
	if _, _, err := st.Get(ctx, wsA, refA); !errors.Is(err, cloud.ErrProvider) {
		t.Fatalf("expected ErrProvider, got %v", err)
	} else if strings.Contains(err.Error(), "calcside-prod-secret-bucket") || strings.Contains(err.Error(), "tok_secret") {
		t.Fatalf("GCS error leaked provider internals: %v", err)
	}
}

func TestGCPKMSKeyProviderConformanceAndRotation(t *testing.T) {
	t.Setenv("GOOGLE_APPLICATION_CREDENTIALS", "")
	keyName := "projects/calcside-prod-1/locations/us-central1/keyRings/calcside/cryptoKeys/vault"

	cloudtest.RunKeyProviderConformance(t, func(t *testing.T) cloud.KeyProvider {
		t.Helper()
		kp, err := gcp.NewKMSKeyProvider(context.Background(), gcp.KMSKeyProviderOptions{
			KeyName: keyName,
			Client:  newFakeKMSClient(t),
		})
		if err != nil {
			t.Fatal(err)
		}
		return kp
	})

	// Rotation: seal under v1, rotate KMS primary to v2, old ciphertext opens, new writes use v2.
	ctx := context.Background()
	ws, _ := cloud.NewTenantScope("ws_rot")
	aad, _ := cloud.TenantAAD(ws, "secret", "sec_1")
	fk := newFakeKMSClient(t)
	kp, err := gcp.NewKMSKeyProvider(ctx, gcp.KMSKeyProviderOptions{KeyName: keyName, Client: fk})
	if err != nil {
		t.Fatal(err)
	}
	ct1, err := kp.Seal(ctx, ws, []byte("before-rotate"), aad)
	if err != nil {
		t.Fatal(err)
	}
	fk.mu.Lock()
	fk.active = "projects/p/locations/l/keyRings/r/cryptoKeys/k/cryptoKeyVersions/2"
	fk.mu.Unlock()

	if active, err := kp.ActiveKeyID(ctx); err != nil || !strings.HasSuffix(active, "/2") {
		t.Fatalf("ActiveKeyID after rotation: %q err=%v", active, err)
	}
	pt1, err := kp.Open(ctx, ws, ct1, aad)
	if err != nil || string(pt1) != "before-rotate" {
		t.Fatalf("open pre-rotation ciphertext: pt=%q err=%v", pt1, err)
	}
	ct2, err := kp.Seal(ctx, ws, []byte("after-rotate"), aad)
	if err != nil {
		t.Fatal(err)
	}
	pt2, err := kp.Open(ctx, ws, ct2, aad)
	if err != nil || string(pt2) != "after-rotate" {
		t.Fatalf("open post-rotation ciphertext: pt=%q err=%v", pt2, err)
	}
}

func TestGCPSecretSourceConformanceAndZeroBackendCrossTenantCalls(t *testing.T) {
	t.Setenv("GOOGLE_APPLICATION_CREDENTIALS", "")
	cloudtest.RunSecretSourceConformance(t, func(t *testing.T, wsA cloud.TenantScope, tenantRef cloud.TenantSecretRef, tenantVal []byte, opRef cloud.OperatorSecretRef, opVal []byte) cloud.SecretSource {
		t.Helper()
		fc := newFakeSecretManagerClient()
		src, err := gcp.NewSecretSource(context.Background(), gcp.SecretSourceOptions{
			Project: "calcside-prod-1",
			Prefix:  "calcside",
			Client:  fc,
		})
		if err != nil {
			t.Fatal(err)
		}
		fc.secrets["calcside-prod-1/"+src.OperatorSecretID(opRef)] = opVal
		fc.secrets["calcside-prod-1/"+src.TenantSecretID(wsA, tenantRef)] = tenantVal
		return src
	})

	ctx := context.Background()
	wsA, _ := cloud.NewTenantScope("ws_alpha")
	wsB, _ := cloud.NewTenantScope("ws_beta")
	fc := newFakeSecretManagerClient()
	src, err := gcp.NewSecretSource(ctx, gcp.SecretSourceOptions{
		Project: "calcside-prod-1",
		Prefix:  "calcside",
		Client:  fc,
	})
	if err != nil {
		t.Fatal(err)
	}
	refA, _ := cloud.NewTenantSecretRef(wsA, "sec_1", "TOKEN")
	if _, err := src.ResolveTenant(ctx, wsB, refA); !errors.Is(err, cloud.ErrCrossTenant) {
		t.Fatalf("cross-tenant ResolveTenant: got %v want ErrCrossTenant", err)
	}
	if fc.calls.Load() != 0 {
		t.Fatalf("wrong-workspace ResolveTenant touched Secret Manager (%d calls)", fc.calls.Load())
	}
}

func TestGCPRejectsStaticServiceAccountCredentials(t *testing.T) {
	saFile := filepath.Join(t.TempDir(), "sa-key.json")
	if err := os.WriteFile(saFile, []byte(`{"type":"service_account","private_key":"-----BEGIN PRIVATE KEY-----"}`), 0o600); err != nil {
		t.Fatal(err)
	}
	t.Setenv("GOOGLE_APPLICATION_CREDENTIALS", saFile)

	if _, err := gcp.NewObjectStore(context.Background(), gcp.ObjectStoreOptions{
		Bucket: "calcside-bucket",
		Client: newFakeGCSClient(),
	}); !errors.Is(err, cloud.ErrConfig) {
		t.Fatalf("NewObjectStore accepted static SA key: %v", err)
	}
	if _, err := gcp.NewKMSKeyProvider(context.Background(), gcp.KMSKeyProviderOptions{
		KeyName: "projects/calcside-prod-1/locations/us-central1/keyRings/r/cryptoKeys/k",
		Client:  newFakeKMSClient(t),
	}); !errors.Is(err, cloud.ErrConfig) {
		t.Fatalf("NewKMSKeyProvider accepted static SA key: %v", err)
	}
	if _, err := gcp.NewSecretSource(context.Background(), gcp.SecretSourceOptions{
		Project: "calcside-prod-1",
		Client:  newFakeSecretManagerClient(),
	}); !errors.Is(err, cloud.ErrConfig) {
		t.Fatalf("NewSecretSource accepted static SA key: %v", err)
	}
}
