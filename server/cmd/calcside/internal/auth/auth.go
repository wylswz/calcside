// Package auth implements principals: Google OIDC sessions (cookie),
// API keys (bearer), and CSRF protection for cookie-authenticated
// requests.
package auth

import (
	"context"
	"crypto/rand"
	"crypto/sha256"
	"encoding/base64"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"net/http"
	"strings"
	"time"

	"calcside/cmd/calcside/internal/service"
	"calcside/internal/cloud"
	"calcside/internal/store"
	"calcside/internal/types"
)

var (
	// ErrWorkspaceNotFound indicates a requested active workspace does not
	// exist or the authenticated session is not a member of it (non-enumerating).
	ErrWorkspaceNotFound = errors.New("workspace not found")
	// ErrWorkspaceForbidden indicates an API key attempted to activate a
	// workspace other than its fixed workspace.
	ErrWorkspaceForbidden = errors.New("a key belongs to one workspace")
	// ErrUserSuspended indicates the authenticated user account is suspended.
	ErrUserSuspended = errors.New("account suspended")
	// ErrWorkspaceSuspended indicates the target workspace is suspended.
	ErrWorkspaceSuspended = errors.New("workspace suspended")
)

var _ = fmt.Sprintf

// Principal is an authenticated user.
type Principal struct {
	User            *store.User
	Kind            types.AuthKind  // session | api_key
	KeyID           string          // set when Kind == api_key
	KeySpec         json.RawMessage // restricted key's instance spec; nil = full access
	KeyMaxInstances int
	KeyViewOnly     bool
	KeyDevelop      bool              // application-bound key that may edit and test the draft
	KeyACL          store.KeyACL      // workspace authority of an unbound key
	KeyBoundID      string            // the single resource (instance/application) a bound key reaches
	KeyWorkspaceID  string            // the workspace the key belongs to
	ActiveWorkspace cloud.TenantScope // server-authorized active workspace scope
	Session         string            // raw session token when cookie-auth
}

// ViaKey reports whether the principal authenticated by API key.
func (p *Principal) ViaKey() bool { return p.Kind == types.AuthAPIKey }

// Restricted reports whether the principal is an API key carrying an
// instance spec.
func (p *Principal) Restricted() bool { return len(p.KeySpec) > 0 }

// Actor maps the transport principal onto the service-layer actor — the
// single mapping used by the REST handlers and the MCP endpoint.
func (p *Principal) Actor() service.Actor {
	scope := p.ActiveWorkspace
	ws := scope.WorkspaceID()
	if !scope.Valid() {
		ws = p.KeyWorkspaceID
		if !p.ViaKey() && p.User != nil {
			ws = store.PersonalWorkspaceID(p.User.ID)
		}
		if s, err := cloud.NewTenantScope(ws); err == nil {
			scope = s
		}
	}
	return service.Actor{
		UserID: p.User.ID, Email: p.User.Email, Kind: p.Kind,
		KeyID: p.KeyID, KeySpec: p.KeySpec, KeyMaxInstances: p.KeyMaxInstances, KeyViewOnly: p.KeyViewOnly, KeyDevelop: p.KeyDevelop, KeyACL: p.KeyACL, KeyBoundID: p.KeyBoundID,
		WorkspaceID:     ws,
		ActiveWorkspace: scope,
	}
}

type ctxKey int

const principalKey ctxKey = 0

// FromContext returns the request principal, or nil.
func FromContext(ctx context.Context) *Principal {
	p, _ := ctx.Value(principalKey).(*Principal)
	return p
}

func withPrincipal(ctx context.Context, p *Principal) context.Context {
	return context.WithValue(ctx, principalKey, p)
}

// SessionCookie is the name of the session cookie.
const SessionCookie = "cs_session"

const (
	apiKeyPrefix    = "cs_"
	sessionCookie   = SessionCookie
	sessionDuration = 7 * 24 * time.Hour
	csrfHeader      = "X-Requested-With"
	csrfValue       = "calcside"
)

// Service wraps the store for auth operations.
type Service struct {
	st           store.Store
	cookieSecure bool
	touch        *keyToucher
}

func NewService(st store.Store, cookieSecure bool) *Service {
	return &Service{st: st, cookieSecure: cookieSecure, touch: newKeyToucher(st, touchFlushEvery)}
}

// Close flushes buffered api-key touches and stops the background
// writer. Safe to call more than once.
func (s *Service) Close() { s.touch.Close() }

func randBytes(n int) []byte {
	b := make([]byte, n)
	_, _ = rand.Read(b)
	return b
}

const b62 = "abcdefghijklmnopqrstuvwxyzABCDEFGHIJKLMNOPQRSTUVWXYZ0123456789"

// NewAPIKey generates `cs_` + 32 random bytes base62, returns the secret
// (shown once) and the row (hash+prefix stored).
func NewAPIKey(userID, name string, expiresAt *time.Time) (secret string, key *store.APIKey) {
	raw := randBytes(32)
	var sb strings.Builder
	for _, b := range raw {
		sb.WriteByte(b62[int(b)%62])
	}
	secret = apiKeyPrefix + sb.String()
	sum := sha256.Sum256([]byte(secret))
	key = &store.APIKey{
		ID:        store.NewID(store.PrefixAPIKey),
		UserID:    userID,
		Name:      name,
		Prefix:    secret[:8],
		Hash:      hex.EncodeToString(sum[:]),
		ExpiresAt: expiresAt,
	}
	return secret, key
}

func hashToken(tok string) string {
	sum := sha256.Sum256([]byte(tok))
	return hex.EncodeToString(sum[:])
}

// CreateSession makes a session for the user and returns the cookie value.
func (s *Service) CreateSession(ctx context.Context, userID string) (string, error) {
	return s.createSession(ctx, userID, "")
}

func (s *Service) createSession(ctx context.Context, userID, passwordHash string) (string, error) {
	raw := base64.RawURLEncoding.EncodeToString(randBytes(32))
	sess := &store.Session{
		Hash:      hashToken(raw),
		UserID:    userID,
		CreatedAt: time.Now().UTC(),
		ExpiresAt: time.Now().Add(sessionDuration).UTC(),
	}
	var err error
	if passwordHash != "" {
		err = s.st.CreatePasswordSession(ctx, sess, passwordHash)
	} else {
		err = s.st.CreateSession(ctx, sess)
	}
	if err != nil {
		return "", err
	}
	return raw, nil
}

func (s *Service) DestroySession(ctx context.Context, raw string) {
	_ = s.st.DeleteSession(ctx, hashToken(raw))
}

func (s *Service) setSessionCookie(w http.ResponseWriter, raw string) {
	http.SetCookie(w, &http.Cookie{
		Name:     sessionCookie,
		Value:    raw,
		Path:     "/",
		HttpOnly: true,
		SameSite: http.SameSiteLaxMode,
		Secure:   s.cookieSecure,
		Expires:  time.Now().Add(sessionDuration),
	})
}

// ClearSessionCookie expires the session cookie on the response.
func (s *Service) ClearSessionCookie(w http.ResponseWriter) {
	s.clearSessionCookie(w)
}

func (s *Service) clearSessionCookie(w http.ResponseWriter) {
	http.SetCookie(w, &http.Cookie{
		Name:     sessionCookie,
		Value:    "",
		Path:     "/",
		HttpOnly: true,
		SameSite: http.SameSiteLaxMode,
		Secure:   s.cookieSecure,
		MaxAge:   -1,
	})
}

// WorkspaceHint reads an untrusted client-supplied workspace hint from the
// request query string (`workspace`) or header (`X-Calcside-Workspace`).
// If both are present and disagree, it returns an error so callers fail closed.
func WorkspaceHint(r *http.Request) (string, error) {
	q := strings.TrimSpace(r.URL.Query().Get("workspace"))
	h := strings.TrimSpace(r.Header.Get("X-Calcside-Workspace"))
	if q != "" && h != "" && q != h {
		return "", ErrWorkspaceNotFound
	}
	if q != "" {
		return q, nil
	}
	return h, nil
}

// ResolveActiveWorkspace validates any client-supplied workspace hint against
// p's fixed key binding or workspace membership and sets p.ActiveWorkspace.
// Services and stores consume p.ActiveWorkspace and never reinterpret hints.
func (s *Service) ResolveActiveWorkspace(ctx context.Context, p *Principal, hint string) error {
	if p == nil || p.User == nil {
		return ErrWorkspaceNotFound
	}
	if p.ViaKey() {
		if hint != "" && hint != p.KeyWorkspaceID {
			return ErrWorkspaceForbidden
		}
		scope, err := cloud.NewTenantScope(p.KeyWorkspaceID)
		if err != nil {
			return ErrWorkspaceNotFound
		}
		if w, werr := s.st.GetWorkspace(ctx, p.KeyWorkspaceID); werr == nil && w.SuspendedAt != nil {
			return ErrWorkspaceSuspended
		}
		p.ActiveWorkspace = scope
		return nil
	}
	defaultWS := store.PersonalWorkspaceID(p.User.ID)
	target := defaultWS
	if hint != "" {
		target = hint
	}
	scope, err := cloud.NewTenantScope(target)
	if err != nil {
		return ErrWorkspaceNotFound
	}
	if hint != "" && target != defaultWS {
		if _, err := s.st.GetMember(ctx, target, p.User.ID); err != nil {
			if errors.Is(err, store.ErrNotFound) {
				return ErrWorkspaceNotFound
			}
			return err
		}
	}
	if w, werr := s.st.GetWorkspace(ctx, target); werr == nil && w.SuspendedAt != nil {
		return ErrWorkspaceSuspended
	}
	p.ActiveWorkspace = scope
	return nil
}

// Resolve finds the principal for a request: bearer API key first, then
// session cookie, and validates any client-supplied workspace hint into an
// immutable ActiveWorkspace scope.
func (s *Service) Resolve(ctx context.Context, r *http.Request) (*Principal, error) {
	if h := r.Header.Get("Authorization"); strings.HasPrefix(h, "Bearer ") {
		tok := strings.TrimPrefix(h, "Bearer ")
		if !strings.HasPrefix(tok, apiKeyPrefix) {
			return nil, errors.New("malformed bearer token")
		}
		k, err := s.st.GetAPIKeyByHash(ctx, hashToken(tok))
		if err != nil {
			return nil, errors.New("invalid API key")
		}
		now := time.Now()
		if k.RevokedAt != nil || (k.ExpiresAt != nil && k.ExpiresAt.Before(now)) {
			return nil, errors.New("API key expired or revoked")
		}
		u, err := s.st.GetUser(ctx, k.UserID)
		if err != nil {
			return nil, errors.New("key owner missing")
		}
		if u.SuspendedAt != nil {
			return nil, ErrUserSuspended
		}
		s.touch.Touch(k.ID, now)
		p := &Principal{User: u, Kind: types.AuthAPIKey, KeyID: k.ID, KeySpec: k.Spec, KeyMaxInstances: k.MaxInstances, KeyViewOnly: k.ViewOnly, KeyDevelop: k.Develop, KeyACL: k.ACL, KeyBoundID: k.BoundID, KeyWorkspaceID: k.WorkspaceID}
		hint, err := WorkspaceHint(r)
		if err != nil {
			return nil, err
		}
		if err := s.ResolveActiveWorkspace(ctx, p, hint); err != nil {
			return nil, err
		}
		return p, nil
	}
	if c, err := r.Cookie(sessionCookie); err == nil && c.Value != "" {
		sess, err := s.st.GetSession(ctx, hashToken(c.Value))
		if err != nil {
			return nil, errors.New("invalid session")
		}
		if sess.ExpiresAt.Before(time.Now()) {
			return nil, errors.New("session expired")
		}
		u, err := s.st.GetUser(ctx, sess.UserID)
		if err != nil {
			return nil, errors.New("session owner missing")
		}
		if u.SuspendedAt != nil {
			return nil, ErrUserSuspended
		}
		p := &Principal{User: u, Kind: types.AuthSession, Session: c.Value}
		hint, err := WorkspaceHint(r)
		if err != nil {
			return nil, err
		}
		if err := s.ResolveActiveWorkspace(ctx, p, hint); err != nil {
			return nil, err
		}
		return p, nil
	}
	return nil, nil
}

// NeedsCSRF reports whether a principal authenticated by cookie or
// dev-mode anonymity must present the CSRF header on mutations.
func NeedsCSRF(p *Principal) bool { return p != nil && !p.ViaKey() }

// CSRFHeaderOK reports whether the request carries the required
// anti-CSRF header.
func CSRFHeaderOK(r *http.Request) bool {
	return r.Header.Get(csrfHeader) == csrfValue
}

// WithPrincipal stores the principal on a context.
func WithPrincipal(ctx context.Context, p *Principal) context.Context {
	return withPrincipal(ctx, p)
}

func writeErr(w http.ResponseWriter, status int, code types.APIErrorCode, msg string) {
	w.Header().Set("Content-Type", "application/json")
	w.WriteHeader(status)
	_ = json.NewEncoder(w).Encode(map[string]any{
		"error": map[string]string{"code": string(code), "message": msg},
	})
}

// LogoutHandler destroys the session cookie.
func (s *Service) LogoutHandler() http.Handler {
	return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if p := FromContext(r.Context()); p != nil && p.Session != "" {
			s.DestroySession(r.Context(), p.Session)
		}
		s.clearSessionCookie(w)
		w.Header().Set("Content-Type", "application/json")
		_ = json.NewEncoder(w).Encode(map[string]any{"ok": true})
	})
}
