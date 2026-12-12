package cloud

import (
	"context"
	"crypto/rand"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"io/fs"
	"maps"
	"os"
	"path/filepath"
	"strings"
	"sync"
	"time"
)

// LocalObjectStoreOptions configures the local filesystem runtime object store.
type LocalObjectStoreOptions struct {
	Dir        string
	MaxBytes   int64
	MaxCount   int
	DefaultTTL time.Duration
	MaxTTL     time.Duration
	Now        func() time.Time
}

type localObjectMeta struct {
	Namespace   string            `json:"namespace"`
	Kind        ObjectKind        `json:"kind"`
	ContentType string            `json:"content_type"`
	Size        int64             `json:"size"`
	CreatedAt   time.Time         `json:"created_at"`
	ExpiresAt   time.Time         `json:"expires_at"`
	Metadata    map[string]string `json:"metadata,omitempty"`
}

// LocalObjectStore stores bounded, expiring runtime objects under an
// operator-configured local directory with tenant-namespaced random keys.
type LocalObjectStore struct {
	dir        string
	maxBytes   int64
	maxCount   int
	defaultTTL time.Duration
	maxTTL     time.Duration
	now        func() time.Time

	mu sync.Mutex
}

// NewLocalObjectStore validates options, ensures the root directory exists,
// and returns a ready LocalObjectStore.
func NewLocalObjectStore(opts LocalObjectStoreOptions) (*LocalObjectStore, error) {
	if err := validateLocalDir("local object store dir", opts.Dir); err != nil {
		return nil, err
	}
	dir := filepath.Clean(opts.Dir)
	if err := os.MkdirAll(dir, 0o700); err != nil {
		return nil, fmt.Errorf("%w: cannot initialize local object store directory", ErrConfig)
	}
	maxBytes := opts.MaxBytes
	if maxBytes <= 0 {
		maxBytes = DefaultObjectMaxBytes
	}
	maxCount := opts.MaxCount
	if maxCount <= 0 {
		maxCount = DefaultObjectMaxCount
	}
	defaultTTL := opts.DefaultTTL
	if defaultTTL <= 0 {
		defaultTTL = DefaultObjectTTL
	}
	maxTTL := opts.MaxTTL
	if maxTTL <= 0 {
		maxTTL = MaxObjectTTL
	}
	if defaultTTL > maxTTL {
		defaultTTL = maxTTL
	}
	nowFn := opts.Now
	if nowFn == nil {
		nowFn = time.Now
	}
	return &LocalObjectStore{
		dir:        dir,
		maxBytes:   maxBytes,
		maxCount:   maxCount,
		defaultTTL: defaultTTL,
		maxTTL:     maxTTL,
		now:        nowFn,
	}, nil
}

func (s *LocalObjectStore) Put(ctx context.Context, scope TenantScope, kind ObjectKind, body []byte, opts PutOptions) (ObjectRef, error) {
	if err := ctx.Err(); err != nil {
		return ObjectRef{}, err
	}
	if err := scope.Validate(); err != nil {
		return ObjectRef{}, err
	}
	if !kind.Valid() {
		return ObjectRef{}, fmt.Errorf("%w: unsupported object kind", ErrInvalidRef)
	}
	limit := s.maxBytes
	if opts.MaxBytes > 0 && opts.MaxBytes < limit {
		limit = opts.MaxBytes
	}
	if int64(len(body)) > limit {
		return ObjectRef{}, ErrTooLarge
	}
	if opts.TTL < 0 {
		return ObjectRef{}, fmt.Errorf("%w: negative object ttl", ErrInvalidRef)
	}
	ttl := opts.TTL
	if ttl == 0 {
		ttl = s.defaultTTL
	}
	if ttl > s.maxTTL {
		ttl = s.maxTTL
	}

	var rnd [16]byte
	if _, err := rand.Read(rnd[:]); err != nil {
		return ObjectRef{}, ErrProvider
	}
	ref, err := NewObjectRef(scope, kind, hex.EncodeToString(rnd[:]))
	if err != nil {
		return ObjectRef{}, err
	}

	s.mu.Lock()
	defer s.mu.Unlock()

	now := s.now().UTC()
	live, err := s.countAndSweepLocked(now)
	if err != nil {
		return ObjectRef{}, ErrProvider
	}
	if live >= s.maxCount {
		return ObjectRef{}, ErrTooLarge
	}

	bodyPath := s.bodyPath(ref)
	metaPath := s.metaPath(ref)
	if err := os.MkdirAll(filepath.Dir(bodyPath), 0o700); err != nil {
		return ObjectRef{}, ErrProvider
	}
	meta := localObjectMeta{
		Namespace:   scope.Namespace(),
		Kind:        kind,
		ContentType: opts.ContentType,
		Size:        int64(len(body)),
		CreatedAt:   now,
		ExpiresAt:   now.Add(ttl),
		Metadata:    maps.Clone(opts.Metadata),
	}
	metaBytes, err := json.Marshal(meta)
	if err != nil {
		return ObjectRef{}, ErrProvider
	}
	if err := atomicWriteFile(bodyPath, body, 0o600); err != nil {
		return ObjectRef{}, ErrProvider
	}
	if err := atomicWriteFile(metaPath, metaBytes, 0o600); err != nil {
		_ = os.Remove(bodyPath)
		return ObjectRef{}, ErrProvider
	}
	return ref, nil
}

func (s *LocalObjectStore) Get(ctx context.Context, scope TenantScope, ref ObjectRef) ([]byte, ObjectMeta, error) {
	if err := ctx.Err(); err != nil {
		return nil, ObjectMeta{}, err
	}
	// Enforce tenant scope BEFORE touching the filesystem.
	if err := ref.ValidateFor(scope); err != nil {
		return nil, ObjectMeta{}, err
	}

	s.mu.Lock()
	defer s.mu.Unlock()

	metaPath := s.metaPath(ref)
	bodyPath := s.bodyPath(ref)
	metaBytes, err := os.ReadFile(metaPath)
	if err != nil {
		if errors.Is(err, os.ErrNotExist) {
			return nil, ObjectMeta{}, ErrNotFound
		}
		return nil, ObjectMeta{}, ErrProvider
	}
	var meta localObjectMeta
	if err := json.Unmarshal(metaBytes, &meta); err != nil {
		return nil, ObjectMeta{}, ErrProvider
	}
	if meta.Namespace != scope.Namespace() {
		return nil, ObjectMeta{}, ErrCrossTenant
	}
	now := s.now().UTC()
	if !now.Before(meta.ExpiresAt) {
		_ = os.Remove(bodyPath)
		_ = os.Remove(metaPath)
		return nil, ObjectMeta{}, ErrExpired
	}
	info, err := os.Stat(bodyPath)
	if err != nil {
		if errors.Is(err, os.ErrNotExist) {
			return nil, ObjectMeta{}, ErrNotFound
		}
		return nil, ObjectMeta{}, ErrProvider
	}
	if info.Size() > s.maxBytes {
		return nil, ObjectMeta{}, ErrTooLarge
	}
	body, err := os.ReadFile(bodyPath)
	if err != nil {
		if errors.Is(err, os.ErrNotExist) {
			return nil, ObjectMeta{}, ErrNotFound
		}
		return nil, ObjectMeta{}, ErrProvider
	}
	if int64(len(body)) > s.maxBytes {
		return nil, ObjectMeta{}, ErrTooLarge
	}
	return body, ObjectMeta{
		ContentType: meta.ContentType,
		Size:        int64(len(body)),
		CreatedAt:   meta.CreatedAt,
		ExpiresAt:   meta.ExpiresAt,
		Metadata:    maps.Clone(meta.Metadata),
	}, nil
}

func (s *LocalObjectStore) Delete(ctx context.Context, scope TenantScope, ref ObjectRef) error {
	if err := ctx.Err(); err != nil {
		return err
	}
	if err := ref.ValidateFor(scope); err != nil {
		return err
	}
	s.mu.Lock()
	defer s.mu.Unlock()

	if err := os.Remove(s.bodyPath(ref)); err != nil && !errors.Is(err, os.ErrNotExist) {
		return ErrProvider
	}
	if err := os.Remove(s.metaPath(ref)); err != nil && !errors.Is(err, os.ErrNotExist) {
		return ErrProvider
	}
	return nil
}

func (s *LocalObjectStore) Check(ctx context.Context) error {
	if err := ctx.Err(); err != nil {
		return err
	}
	info, err := os.Stat(s.dir)
	if err != nil || !info.IsDir() {
		return ErrProvider
	}
	probe, err := os.CreateTemp(s.dir, ".health-*")
	if err != nil {
		return ErrProvider
	}
	name := probe.Name()
	_ = probe.Close()
	_ = os.Remove(name)
	return nil
}

// SweepExpired removes all expired objects from the local directory and
// returns the number of removed objects.
func (s *LocalObjectStore) SweepExpired(ctx context.Context) (int, error) {
	if err := ctx.Err(); err != nil {
		return 0, err
	}
	s.mu.Lock()
	defer s.mu.Unlock()
	now := s.now().UTC()
	removed := 0
	tenantRoot := filepath.Join(s.dir, "tenant")
	if _, err := os.Stat(tenantRoot); errors.Is(err, os.ErrNotExist) {
		return 0, nil
	}
	err := filepath.WalkDir(tenantRoot, func(path string, d fs.DirEntry, err error) error {
		if err != nil {
			if errors.Is(err, os.ErrNotExist) {
				return nil
			}
			return err
		}
		if d.IsDir() || !strings.HasSuffix(path, ".meta.json") {
			return nil
		}
		raw, rerr := os.ReadFile(path)
		if rerr != nil {
			return nil
		}
		var meta localObjectMeta
		if json.Unmarshal(raw, &meta) == nil && !now.Before(meta.ExpiresAt) {
			_ = os.Remove(strings.TrimSuffix(path, ".meta.json"))
			_ = os.Remove(path)
			removed++
		}
		return nil
	})
	if err != nil {
		return removed, ErrProvider
	}
	return removed, nil
}

func (s *LocalObjectStore) countAndSweepLocked(now time.Time) (int, error) {
	tenantRoot := filepath.Join(s.dir, "tenant")
	if _, err := os.Stat(tenantRoot); errors.Is(err, os.ErrNotExist) {
		return 0, nil
	}
	live := 0
	err := filepath.WalkDir(tenantRoot, func(path string, d fs.DirEntry, err error) error {
		if err != nil {
			if errors.Is(err, os.ErrNotExist) {
				return nil
			}
			return err
		}
		if d.IsDir() || !strings.HasSuffix(path, ".meta.json") {
			return nil
		}
		raw, rerr := os.ReadFile(path)
		if rerr != nil {
			return nil
		}
		var meta localObjectMeta
		if json.Unmarshal(raw, &meta) != nil || !now.Before(meta.ExpiresAt) {
			_ = os.Remove(strings.TrimSuffix(path, ".meta.json"))
			_ = os.Remove(path)
			return nil
		}
		live++
		return nil
	})
	return live, err
}

func (s *LocalObjectStore) bodyPath(ref ObjectRef) string {
	return filepath.Join(s.dir, filepath.FromSlash(ref.Key()))
}

func (s *LocalObjectStore) metaPath(ref ObjectRef) string {
	return s.bodyPath(ref) + ".meta.json"
}

func atomicWriteFile(path string, data []byte, perm fs.FileMode) error {
	tmp, err := os.CreateTemp(filepath.Dir(path), ".tmp-*")
	if err != nil {
		return err
	}
	tmpName := tmp.Name()
	ok := false
	defer func() {
		if !ok {
			_ = tmp.Close()
			_ = os.Remove(tmpName)
		}
	}()
	if err := tmp.Chmod(perm); err != nil {
		return err
	}
	if _, err := tmp.Write(data); err != nil {
		return err
	}
	if err := tmp.Close(); err != nil {
		return err
	}
	if err := os.Rename(tmpName, path); err != nil {
		return err
	}
	ok = true
	return nil
}
