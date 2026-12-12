package api

import (
	"context"
	"crypto/rand"
	"crypto/sha256"
	"crypto/subtle"
	"encoding/base64"
	"encoding/hex"
	"errors"
	"log/slog"
	"net"
	"net/http"
	"net/url"
	"os"
	"strconv"
	"strings"
	"sync"
	"time"

	"github.com/gin-gonic/gin"

	"calcside/cmd/calcside/internal/artifact"
	"calcside/cmd/calcside/internal/auth"
	"calcside/cmd/calcside/internal/guardrails"
	"calcside/cmd/calcside/internal/service"
	"calcside/cmd/calcside/internal/service/sandbox"
	"calcside/internal/cloud"
	"calcside/internal/runtime"
	"calcside/internal/types"
)

const maxPreviewBodyBytes = runtime.MaxArtifactTotalBytes

type latestPreview struct {
	scope   cloud.TenantScope
	ref     cloud.ObjectRef
	expires time.Time
}

// ArtifactPreviews creates and serves short-lived isolated HTML preview
// snapshots backed by tenant-scoped shared cloud.ObjectStore storage so
// previews created on one API replica are retrievable from any replica.
type ArtifactPreviews struct {
	base          *url.URL
	consoleOrigin string
	allowScripts  bool
	sandbox       *sandbox.Service
	objStore      cloud.ObjectStore
	ownedTempDir  string
	now           func() time.Time
	slots         chan struct{}
	tenantSlots   *guardrails.ConcurrencyLimiter

	mu     sync.Mutex
	latest map[string]latestPreview // workspace/user/instance -> latest ref for proactive replacement cleanup
	closed bool
}

func NewArtifactPreviews(cfg artifact.Config, sbx *sandbox.Service, objStore cloud.ObjectStore) (*ArtifactPreviews, error) {
	base, console, err := cfg.Origins()
	if err != nil {
		return nil, err
	}
	var ownedDir string
	if objStore == nil {
		dir, err := os.MkdirTemp("", "calcside-previews-*")
		if err != nil {
			return nil, err
		}
		store, err := cloud.NewLocalObjectStore(cloud.LocalObjectStoreOptions{
			Dir:        dir,
			MaxBytes:   maxPreviewBodyBytes,
			DefaultTTL: artifact.PreviewTTLSeconds * time.Second,
			MaxTTL:     artifact.PreviewTTLSeconds * time.Second,
		})
		if err != nil {
			_ = os.RemoveAll(dir)
			return nil, err
		}
		objStore = store
		ownedDir = dir
	}
	return &ArtifactPreviews{
		base:          base,
		consoleOrigin: console,
		allowScripts:  cfg.AllowScripts,
		sandbox:       sbx,
		objStore:      objStore,
		ownedTempDir:  ownedDir,
		now:           time.Now,
		slots:         make(chan struct{}, 4),
		tenantSlots:   guardrails.NewConcurrencyLimiter(2),
		latest:        map[string]latestPreview{},
	}, nil
}

func (p *ArtifactPreviews) Close() {
	p.mu.Lock()
	p.closed = true
	p.latest = map[string]latestPreview{}
	dir := p.ownedTempDir
	p.ownedTempDir = ""
	p.mu.Unlock()
	if dir != "" {
		_ = os.RemoveAll(dir)
	}
}

func encodePreviewTicket(scope cloud.TenantScope, secret string) string {
	wsB64 := base64.RawURLEncoding.EncodeToString([]byte(scope.WorkspaceID()))
	return wsB64 + "." + secret
}

func decodePreviewTicket(raw string) (cloud.TenantScope, string, bool) {
	wsB64, secret, ok := strings.Cut(raw, ".")
	if !ok || wsB64 == "" || len(secret) != 43 {
		return cloud.TenantScope{}, "", false
	}
	wsBytes, err := base64.RawURLEncoding.DecodeString(wsB64)
	if err != nil || len(wsBytes) == 0 {
		return cloud.TenantScope{}, "", false
	}
	scope, err := cloud.NewTenantScope(string(wsBytes))
	if err != nil {
		return cloud.TenantScope{}, "", false
	}
	return scope, secret, true
}

func (p *ArtifactPreviews) create(ctx context.Context, scope cloud.TenantScope, userID, instanceID string, epoch int64, body []byte, interactive bool, instanceExpiry time.Time) (string, time.Time, error) {
	if err := scope.Validate(); err != nil {
		return "", time.Time{}, service.Errf(types.ErrCodeBadSpec, "invalid workspace scope")
	}
	if len(body) > maxPreviewBodyBytes {
		return "", time.Time{}, service.Errf(types.ErrCodeBadSpec, "preview exceeds maximum size")
	}
	var ticketBytes [32]byte
	if _, err := rand.Read(ticketBytes[:]); err != nil {
		return "", time.Time{}, service.Errf(types.ErrCodeInternal, "preview storage unavailable")
	}
	secretTicket := base64.RawURLEncoding.EncodeToString(ticketBytes[:])
	ticketSum := sha256.Sum256([]byte(secretTicket))

	now := p.now()
	expiry := now.Add(artifact.PreviewTTLSeconds * time.Second)
	if instanceExpiry.Before(expiry) {
		expiry = instanceExpiry
	}
	if !expiry.After(now) {
		return "", time.Time{}, service.Errf(types.ErrCodeNotRunning, "instance expired")
	}
	ttl := expiry.Sub(now)

	p.mu.Lock()
	if p.closed {
		p.mu.Unlock()
		return "", time.Time{}, service.Errf(types.ErrCodeTooMany, "preview capacity reached; close stale instances or wait for previews to expire")
	}
	p.mu.Unlock()

	ref, err := p.objStore.Put(ctx, scope, cloud.ObjectKindPreview, body, cloud.PutOptions{
		ContentType: "text/html; charset=utf-8",
		TTL:         ttl,
		MaxBytes:    maxPreviewBodyBytes,
		Metadata: map[string]string{
			"workspace_id":  scope.WorkspaceID(),
			"user_id":       userID,
			"instance_id":   instanceID,
			"epoch":         strconv.FormatInt(epoch, 10),
			"interactive":   strconv.FormatBool(interactive),
			"ticket_sha256": hex.EncodeToString(ticketSum[:]),
			"expires_unix":  strconv.FormatInt(expiry.UnixNano(), 10),
		},
	})
	if err != nil {
		if errors.Is(err, cloud.ErrTooLarge) {
			return "", time.Time{}, service.Errf(types.ErrCodeBadSpec, "preview exceeds maximum size")
		}
		slog.Error("artifact preview store put failed", "workspace_id", scope.WorkspaceID(), "instance_id", instanceID, "err", err)
		return "", time.Time{}, service.Errf(types.ErrCodeInternal, "preview storage unavailable")
	}

	// Proactively replace any previous preview created by this replica for the same instance.
	replaceKey := scope.WorkspaceID() + "\x00" + userID + "\x00" + instanceID
	var prev *latestPreview
	p.mu.Lock()
	for k, v := range p.latest {
		if !v.expires.After(now) {
			delete(p.latest, k)
		}
	}
	if old, ok := p.latest[replaceKey]; ok {
		cp := old
		prev = &cp
	}
	p.latest[replaceKey] = latestPreview{scope: scope, ref: ref, expires: expiry}
	p.mu.Unlock()
	if prev != nil {
		_ = p.objStore.Delete(ctx, prev.scope, prev.ref)
	}

	u := *p.base
	u.Host = ref.ObjectID() + "." + p.base.Host
	u.Path = "/"
	u.RawQuery = url.Values{"ticket": []string{encodePreviewTicket(scope, secretTicket)}}.Encode()
	return u.String(), expiry, nil
}

func (p *ArtifactPreviews) matchesHost(host string) bool {
	if p == nil || p.base == nil {
		return false
	}
	if h, _, err := net.SplitHostPort(host); err == nil {
		host = h
	}
	host = strings.TrimSuffix(strings.ToLower(host), ".")
	return host == p.base.Hostname() || strings.HasSuffix(host, "."+p.base.Hostname())
}

func (p *ArtifactPreviews) Wrap(next http.Handler) http.Handler {
	if p == nil || p.base == nil {
		return next
	}
	return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if !p.matchesHost(r.Host) {
			next.ServeHTTP(w, r)
			return
		}
		p.serve(w, r)
	})
}

func artifactHeaders(h http.Header) {
	h.Set("Cache-Control", "private, no-store")
	h.Set("Referrer-Policy", "no-referrer")
	h.Set("X-Content-Type-Options", "nosniff")
}

func (p *ArtifactPreviews) serve(w http.ResponseWriter, r *http.Request) {
	artifactHeaders(w.Header())
	w.Header().Set("Content-Security-Policy", "default-src 'none'; sandbox; frame-ancestors "+p.consoleOrigin)
	unavailable := func() { http.Error(w, "preview unavailable", http.StatusNotFound) }
	if r.Method != http.MethodGet && r.Method != http.MethodHead || r.URL.Path != "/" {
		unavailable()
		return
	}
	host := r.Host
	if h, _, err := net.SplitHostPort(host); err == nil {
		host = h
	}
	host = strings.TrimSuffix(strings.ToLower(host), ".")
	objID := strings.TrimSuffix(host, "."+p.base.Hostname())
	if objID == host || len(objID) < 8 || len(objID) > 128 || strings.Contains(objID, ".") {
		unavailable()
		return
	}
	scope, secretTicket, ok := decodePreviewTicket(r.URL.Query().Get("ticket"))
	if !ok {
		unavailable()
		return
	}
	ref, err := cloud.NewObjectRef(scope, cloud.ObjectKindPreview, objID)
	if err != nil {
		unavailable()
		return
	}

	select {
	case p.slots <- struct{}{}:
		defer func() { <-p.slots }()
	default:
		http.Error(w, "preview temporarily unavailable", http.StatusTooManyRequests)
		return
	}

	ctx, cancel := context.WithTimeout(r.Context(), 2*time.Second)
	defer cancel()

	body, meta, err := p.objStore.Get(ctx, scope, ref)
	if err != nil {
		if !errors.Is(err, cloud.ErrNotFound) && !errors.Is(err, cloud.ErrExpired) && !errors.Is(err, cloud.ErrCrossTenant) {
			slog.Error("artifact preview store get failed", "workspace_id", scope.WorkspaceID(), "err", err)
		}
		unavailable()
		return
	}

	// Verify metadata workspace binding, ticket digest, and short TTL.
	if meta.Metadata["workspace_id"] != scope.WorkspaceID() {
		unavailable()
		return
	}
	wantHex := meta.Metadata["ticket_sha256"]
	wantDigest, err := hex.DecodeString(wantHex)
	if err != nil || len(wantDigest) != 32 {
		unavailable()
		return
	}
	gotDigest := sha256.Sum256([]byte(secretTicket))
	if subtle.ConstantTimeCompare(gotDigest[:], wantDigest) != 1 {
		unavailable()
		return
	}
	expNano, err := strconv.ParseInt(meta.Metadata["expires_unix"], 10, 64)
	if err != nil {
		unavailable()
		return
	}
	expires := time.Unix(0, expNano)
	if !expires.After(p.now()) {
		_ = p.objStore.Delete(ctx, scope, ref)
		unavailable()
		return
	}
	epoch, err := strconv.ParseInt(meta.Metadata["epoch"], 10, 64)
	if err != nil {
		unavailable()
		return
	}
	userID := meta.Metadata["user_id"]
	instanceID := meta.Metadata["instance_id"]
	interactive := meta.Metadata["interactive"] == "true"

	if p.sandbox != nil {
		if err := p.sandbox.ArtifactAlive(ctx, userID, instanceID, epoch); err != nil {
			_ = p.objStore.Delete(ctx, scope, ref)
			unavailable()
			return
		}
	}

	sandboxValue, script := "sandbox", "script-src 'none'"
	if interactive {
		sandboxValue += " allow-scripts"
		script = "script-src 'unsafe-inline' data:"
	}
	w.Header().Set("Content-Type", "text/html; charset=utf-8")
	w.Header().Set("Content-Security-Policy", sandboxValue+"; default-src 'none'; "+script+"; style-src 'unsafe-inline'; img-src data:; font-src 'none'; connect-src 'none'; frame-src 'none'; object-src 'none'; worker-src 'none'; base-uri 'none'; form-action 'none'; frame-ancestors "+p.consoleOrigin)
	w.Header().Set("Permissions-Policy", "camera=(), microphone=(), geolocation=(), payment=(), usb=(), serial=(), clipboard-read=(), clipboard-write=(), display-capture=(), fullscreen=(), storage-access=()")
	w.Header().Set("Cross-Origin-Opener-Policy", "same-origin")
	if r.Method == http.MethodGet {
		_, _ = w.Write(body)
	} else {
		w.WriteHeader(http.StatusOK)
	}
}

func (p *ArtifactPreviews) limit() gin.HandlerFunc {
	return func(c *gin.Context) {
		if !strings.HasSuffix(c.Request.URL.Path, "/artifacts/preview") && !strings.HasSuffix(c.Request.URL.Path, "/artifacts/export") {
			c.Next()
			return
		}
		if p.tenantSlots != nil {
			if pr := auth.FromContext(c.Request.Context()); pr != nil {
				releaseTenant, ok := p.tenantSlots.Acquire(pr.Actor().WorkspaceID)
				if !ok {
					artifactHeaders(c.Writer.Header())
					writeErr(c.Writer, http.StatusTooManyRequests, types.ErrCodeTooMany, "workspace concurrent artifact limit reached")
					c.Abort()
					return
				}
				defer releaseTenant()
			}
		}
		select {
		case p.slots <- struct{}{}:
			defer func() { <-p.slots }()
			c.Next()
		default:
			artifactHeaders(c.Writer.Header())
			writeErr(c.Writer, http.StatusTooManyRequests, types.ErrCodeTooMany, "too many concurrent artifact operations")
			c.Abort()
		}
	}
}
