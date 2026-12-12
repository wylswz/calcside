package gcp

import (
	"bytes"
	"context"
	"crypto/rand"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"maps"
	"mime/multipart"
	"net/http"
	"net/textproto"
	"net/url"
	"strings"
	"sync"
	"time"

	"calcside/internal/cloud"
)

const (
	metaKeyNamespace = "calcside-tenant-ns"
	metaKeyKind      = "calcside-kind"
	metaKeyExpiresAt = "calcside-expires-at"
	metaKeyUserPref  = "calcside-u-"
)

// GCSClient is the narrow transport interface used by ObjectStore to talk to
// Google Cloud Storage, enabling deterministic unit tests with fake clients.
type GCSClient interface {
	PutObject(ctx context.Context, bucket, name, contentType string, metadata map[string]string, body []byte) error
	GetObject(ctx context.Context, bucket, name string, maxBytes int64) (body []byte, contentType string, metadata map[string]string, createdAt time.Time, err error)
	DeleteObject(ctx context.Context, bucket, name string) error
	CheckBucket(ctx context.Context, bucket string) error
}

// ObjectStoreOptions configures the GCP Cloud Storage runtime object store.
type ObjectStoreOptions struct {
	Bucket     string
	MaxBytes   int64
	MaxCount   int
	DefaultTTL time.Duration
	MaxTTL     time.Duration
	Now        func() time.Time
	// Client overrides the default ADC HTTP client (primarily for tests).
	Client GCSClient
}

// ObjectStore implements cloud.ObjectStore backed by Google Cloud Storage.
type ObjectStore struct {
	bucket     string
	maxBytes   int64
	maxCount   int
	defaultTTL time.Duration
	maxTTL     time.Duration
	now        func() time.Time
	client     GCSClient

	mu      sync.Mutex
	tracked map[string]time.Time
}

// NewObjectStore validates configuration, rejects static credentials when using
// default ADC, and returns a GCS-backed cloud.ObjectStore.
func NewObjectStore(ctx context.Context, opts ObjectStoreOptions) (*ObjectStore, error) {
	cfg := cloud.ProviderConfig{
		ObjectStoreProvider: cloud.ProviderGCP,
		GCPBucket:           opts.Bucket,
		ObjectMaxBytes:      opts.MaxBytes,
		ObjectMaxCount:      opts.MaxCount,
	}
	if err := cfg.NormalizeAndValidate(); err != nil {
		return nil, err
	}
	client := opts.Client
	if client == nil {
		hc, err := NewADCHTTPClient(ctx, "https://www.googleapis.com/auth/devstorage.read_write")
		if err != nil {
			return nil, err
		}
		client = &httpGCSClient{
			httpClient: hc,
			baseURL:    "https://storage.googleapis.com",
		}
	}
	defaultTTL := opts.DefaultTTL
	if defaultTTL <= 0 {
		defaultTTL = cloud.DefaultObjectTTL
	}
	maxTTL := opts.MaxTTL
	if maxTTL <= 0 {
		maxTTL = cloud.MaxObjectTTL
	}
	if defaultTTL > maxTTL {
		defaultTTL = maxTTL
	}
	nowFn := opts.Now
	if nowFn == nil {
		nowFn = time.Now
	}
	return &ObjectStore{
		bucket:     opts.Bucket,
		maxBytes:   cfg.ObjectMaxBytes,
		maxCount:   cfg.ObjectMaxCount,
		defaultTTL: defaultTTL,
		maxTTL:     maxTTL,
		now:        nowFn,
		client:     client,
		tracked:    make(map[string]time.Time),
	}, nil
}

func (s *ObjectStore) Put(ctx context.Context, scope cloud.TenantScope, kind cloud.ObjectKind, body []byte, opts cloud.PutOptions) (cloud.ObjectRef, error) {
	if err := ctx.Err(); err != nil {
		return cloud.ObjectRef{}, err
	}
	if err := scope.Validate(); err != nil {
		return cloud.ObjectRef{}, err
	}
	if !kind.Valid() {
		return cloud.ObjectRef{}, fmt.Errorf("%w: unsupported object kind", cloud.ErrInvalidRef)
	}
	limit := s.maxBytes
	if opts.MaxBytes > 0 && opts.MaxBytes < limit {
		limit = opts.MaxBytes
	}
	if int64(len(body)) > limit {
		return cloud.ObjectRef{}, cloud.ErrTooLarge
	}
	if opts.TTL < 0 {
		return cloud.ObjectRef{}, fmt.Errorf("%w: negative object ttl", cloud.ErrInvalidRef)
	}
	ttl := opts.TTL
	if ttl == 0 {
		ttl = s.defaultTTL
	}
	if ttl > s.maxTTL {
		ttl = s.maxTTL
	}

	now := s.now().UTC()
	exp := now.Add(ttl)

	s.mu.Lock()
	for k, t := range s.tracked {
		if !now.Before(t) {
			delete(s.tracked, k)
		}
	}
	if len(s.tracked) >= s.maxCount {
		s.mu.Unlock()
		return cloud.ObjectRef{}, cloud.ErrTooLarge
	}
	s.mu.Unlock()

	var rnd [16]byte
	if _, err := rand.Read(rnd[:]); err != nil {
		return cloud.ObjectRef{}, cloud.ErrProvider
	}
	ref, err := cloud.NewObjectRef(scope, kind, hex.EncodeToString(rnd[:]))
	if err != nil {
		return cloud.ObjectRef{}, err
	}

	meta := make(map[string]string, len(opts.Metadata)+3)
	meta[metaKeyNamespace] = scope.Namespace()
	meta[metaKeyKind] = string(kind)
	meta[metaKeyExpiresAt] = exp.Format(time.RFC3339Nano)
	for k, v := range opts.Metadata {
		meta[metaKeyUserPref+k] = v
	}

	if err := s.client.PutObject(ctx, s.bucket, ref.Key(), opts.ContentType, meta, body); err != nil {
		return cloud.ObjectRef{}, sanitizeGCSError(err)
	}
	s.mu.Lock()
	s.tracked[ref.Key()] = exp
	s.mu.Unlock()
	return ref, nil
}

func (s *ObjectStore) Get(ctx context.Context, scope cloud.TenantScope, ref cloud.ObjectRef) ([]byte, cloud.ObjectMeta, error) {
	if err := ctx.Err(); err != nil {
		return nil, cloud.ObjectMeta{}, err
	}
	// Validate scope and reference namespace BEFORE calling GCS.
	if err := ref.ValidateFor(scope); err != nil {
		return nil, cloud.ObjectMeta{}, err
	}
	body, contentType, rawMeta, createdAt, err := s.client.GetObject(ctx, s.bucket, ref.Key(), s.maxBytes)
	if err != nil {
		return nil, cloud.ObjectMeta{}, sanitizeGCSError(err)
	}
	if int64(len(body)) > s.maxBytes {
		return nil, cloud.ObjectMeta{}, cloud.ErrTooLarge
	}
	if rawMeta[metaKeyNamespace] != scope.Namespace() {
		return nil, cloud.ObjectMeta{}, cloud.ErrCrossTenant
	}
	expStr := rawMeta[metaKeyExpiresAt]
	exp, err := time.Parse(time.RFC3339Nano, expStr)
	if err != nil {
		return nil, cloud.ObjectMeta{}, cloud.ErrProvider
	}
	now := s.now().UTC()
	if !now.Before(exp) {
		_ = s.client.DeleteObject(ctx, s.bucket, ref.Key())
		s.mu.Lock()
		delete(s.tracked, ref.Key())
		s.mu.Unlock()
		return nil, cloud.ObjectMeta{}, cloud.ErrExpired
	}
	userMeta := make(map[string]string)
	for k, v := range rawMeta {
		if strings.HasPrefix(k, metaKeyUserPref) {
			userMeta[strings.TrimPrefix(k, metaKeyUserPref)] = v
		}
	}
	if len(userMeta) == 0 {
		userMeta = nil
	}
	return body, cloud.ObjectMeta{
		ContentType: contentType,
		Size:        int64(len(body)),
		CreatedAt:   createdAt,
		ExpiresAt:   exp,
		Metadata:    maps.Clone(userMeta),
	}, nil
}

func (s *ObjectStore) Delete(ctx context.Context, scope cloud.TenantScope, ref cloud.ObjectRef) error {
	if err := ctx.Err(); err != nil {
		return err
	}
	if err := ref.ValidateFor(scope); err != nil {
		return err
	}
	err := s.client.DeleteObject(ctx, s.bucket, ref.Key())
	s.mu.Lock()
	delete(s.tracked, ref.Key())
	s.mu.Unlock()
	if err != nil && !errors.Is(err, cloud.ErrNotFound) {
		return sanitizeGCSError(err)
	}
	return nil
}

func (s *ObjectStore) Check(ctx context.Context) error {
	if err := ctx.Err(); err != nil {
		return err
	}
	if err := s.client.CheckBucket(ctx, s.bucket); err != nil {
		return sanitizeGCSError(err)
	}
	return nil
}

func sanitizeGCSError(err error) error {
	switch {
	case errors.Is(err, cloud.ErrNotFound):
		return cloud.ErrNotFound
	case errors.Is(err, cloud.ErrExpired):
		return cloud.ErrExpired
	case errors.Is(err, cloud.ErrTooLarge):
		return cloud.ErrTooLarge
	case errors.Is(err, cloud.ErrCrossTenant):
		return cloud.ErrCrossTenant
	case errors.Is(err, context.Canceled), errors.Is(err, context.DeadlineExceeded):
		return err
	default:
		// Strip bucket names, raw HTTP status/body, and provider internals.
		return cloud.ErrProvider
	}
}

type httpGCSClient struct {
	httpClient *http.Client
	baseURL    string
}

func (c *httpGCSClient) PutObject(ctx context.Context, bucket, name, contentType string, metadata map[string]string, body []byte) error {
	if contentType == "" {
		contentType = "application/octet-stream"
	}
	var buf bytes.Buffer
	mw := multipart.NewWriter(&buf)
	metaHeader := make(textproto.MIMEHeader)
	metaHeader.Set("Content-Type", "application/json; charset=UTF-8")
	metaPart, err := mw.CreatePart(metaHeader)
	if err != nil {
		return cloud.ErrProvider
	}
	metaDoc := map[string]any{
		"name":        name,
		"contentType": contentType,
		"metadata":    metadata,
	}
	if err := json.NewEncoder(metaPart).Encode(metaDoc); err != nil {
		return cloud.ErrProvider
	}
	bodyHeader := make(textproto.MIMEHeader)
	bodyHeader.Set("Content-Type", contentType)
	bodyPart, err := mw.CreatePart(bodyHeader)
	if err != nil {
		return cloud.ErrProvider
	}
	if _, err := bodyPart.Write(body); err != nil {
		return cloud.ErrProvider
	}
	if err := mw.Close(); err != nil {
		return cloud.ErrProvider
	}

	u := fmt.Sprintf("%s/upload/storage/v1/b/%s/o?uploadType=multipart", c.baseURL, url.PathEscape(bucket))
	req, err := http.NewRequestWithContext(ctx, http.MethodPost, u, &buf)
	if err != nil {
		return cloud.ErrProvider
	}
	req.Header.Set("Content-Type", "multipart/related; boundary="+mw.Boundary())
	resp, err := c.httpClient.Do(req)
	if err != nil {
		return cloud.ErrProvider
	}
	defer resp.Body.Close()
	_, _ = io.Copy(io.Discard, io.LimitReader(resp.Body, 4096))
	if resp.StatusCode >= 200 && resp.StatusCode < 300 {
		return nil
	}
	return cloud.ErrProvider
}

func (c *httpGCSClient) GetObject(ctx context.Context, bucket, name string, maxBytes int64) ([]byte, string, map[string]string, time.Time, error) {
	metaURL := fmt.Sprintf("%s/storage/v1/b/%s/o/%s", c.baseURL, url.PathEscape(bucket), url.PathEscape(name))
	req, err := http.NewRequestWithContext(ctx, http.MethodGet, metaURL, nil)
	if err != nil {
		return nil, "", nil, time.Time{}, cloud.ErrProvider
	}
	resp, err := c.httpClient.Do(req)
	if err != nil {
		return nil, "", nil, time.Time{}, cloud.ErrProvider
	}
	defer resp.Body.Close()
	if resp.StatusCode == http.StatusNotFound {
		return nil, "", nil, time.Time{}, cloud.ErrNotFound
	}
	if resp.StatusCode < 200 || resp.StatusCode >= 300 {
		return nil, "", nil, time.Time{}, cloud.ErrProvider
	}
	var doc struct {
		ContentType string            `json:"contentType"`
		Metadata    map[string]string `json:"metadata"`
		TimeCreated time.Time         `json:"timeCreated"`
	}
	if err := json.NewDecoder(io.LimitReader(resp.Body, 64<<10)).Decode(&doc); err != nil {
		return nil, "", nil, time.Time{}, cloud.ErrProvider
	}

	mediaURL := metaURL + "?alt=media"
	mreq, err := http.NewRequestWithContext(ctx, http.MethodGet, mediaURL, nil)
	if err != nil {
		return nil, "", nil, time.Time{}, cloud.ErrProvider
	}
	mresp, err := c.httpClient.Do(mreq)
	if err != nil {
		return nil, "", nil, time.Time{}, cloud.ErrProvider
	}
	defer mresp.Body.Close()
	if mresp.StatusCode == http.StatusNotFound {
		return nil, "", nil, time.Time{}, cloud.ErrNotFound
	}
	if mresp.StatusCode < 200 || mresp.StatusCode >= 300 {
		return nil, "", nil, time.Time{}, cloud.ErrProvider
	}
	body, err := io.ReadAll(io.LimitReader(mresp.Body, maxBytes+1))
	if err != nil {
		return nil, "", nil, time.Time{}, cloud.ErrProvider
	}
	if int64(len(body)) > maxBytes {
		return nil, "", nil, time.Time{}, cloud.ErrTooLarge
	}
	return body, doc.ContentType, doc.Metadata, doc.TimeCreated.UTC(), nil
}

func (c *httpGCSClient) DeleteObject(ctx context.Context, bucket, name string) error {
	u := fmt.Sprintf("%s/storage/v1/b/%s/o/%s", c.baseURL, url.PathEscape(bucket), url.PathEscape(name))
	req, err := http.NewRequestWithContext(ctx, http.MethodDelete, u, nil)
	if err != nil {
		return cloud.ErrProvider
	}
	resp, err := c.httpClient.Do(req)
	if err != nil {
		return cloud.ErrProvider
	}
	defer resp.Body.Close()
	_, _ = io.Copy(io.Discard, io.LimitReader(resp.Body, 4096))
	if resp.StatusCode == http.StatusNotFound {
		return cloud.ErrNotFound
	}
	if resp.StatusCode >= 200 && resp.StatusCode < 300 {
		return nil
	}
	return cloud.ErrProvider
}

func (c *httpGCSClient) CheckBucket(ctx context.Context, bucket string) error {
	u := fmt.Sprintf("%s/storage/v1/b/%s?projection=noAcl", c.baseURL, url.PathEscape(bucket))
	req, err := http.NewRequestWithContext(ctx, http.MethodGet, u, nil)
	if err != nil {
		return cloud.ErrProvider
	}
	resp, err := c.httpClient.Do(req)
	if err != nil {
		return cloud.ErrProvider
	}
	defer resp.Body.Close()
	_, _ = io.Copy(io.Discard, io.LimitReader(resp.Body, 4096))
	if resp.StatusCode >= 200 && resp.StatusCode < 300 {
		return nil
	}
	return cloud.ErrProvider
}
