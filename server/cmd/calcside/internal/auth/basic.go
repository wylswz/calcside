package auth

import (
	"context"
	"crypto/sha256"
	"crypto/subtle"
	"encoding/base64"
	"encoding/json"
	"errors"
	"fmt"
	"net"
	"net/http"
	"net/mail"
	"net/url"
	"strconv"
	"strings"
	"sync"
	"time"

	"golang.org/x/crypto/bcrypt"

	"calcside/internal/store"
	"calcside/internal/types"
)

type loginWindow struct {
	start    time.Time
	attempts int
}

type BasicLogin struct {
	svc          *Service
	username     string
	usernameHash [sha256.Size]byte
	passwordHash []byte
	mu           sync.Mutex
	buckets      map[string]*loginWindow
	window       time.Time // tracks last window start for legacy single-key tests
}

func ValidatePassword(password string) error {
	if len(password) < 8 || len(password) > 72 {
		return fmt.Errorf("password must contain 8-72 bytes")
	}
	return nil
}

func ValidateAdminCredentials(username, password string) error {
	if username == "" && password == "" {
		return nil
	}
	if username == "" || password == "" {
		return fmt.Errorf("--admin-username and --admin-password must be configured together")
	}
	valid := len(username) <= 64 && !strings.ContainsFunc(username, func(r rune) bool {
		return !(r >= 'a' && r <= 'z' || r >= 'A' && r <= 'Z' || r >= '0' && r <= '9' || strings.ContainsRune("._-", r))
	})
	if !valid && len(username) <= 254 && !strings.ContainsAny(username, ":\r\n") {
		address, err := mail.ParseAddress(username)
		valid = err == nil && address.Address == username && address.Name == ""
	}
	if !valid {
		return fmt.Errorf("--admin-username must be a simple username (1-64 characters) or an email address (up to 254 bytes)")
	}
	if err := ValidatePassword(password); err != nil {
		return fmt.Errorf("--admin-password: %w", err)
	}
	return nil
}

func NewBasicLogin(ctx context.Context, svc *Service, username, password string) (*BasicLogin, error) {
	if err := ValidateAdminCredentials(username, password); err != nil {
		return nil, err
	}
	if username == "" {
		enabled, err := svc.st.HasPasswordUsers(ctx)
		if err != nil || !enabled {
			return nil, err
		}
		password = base64.RawURLEncoding.EncodeToString(randBytes(32))
	}
	hash, err := bcrypt.GenerateFromPassword([]byte(password), bcrypt.DefaultCost)
	if err != nil {
		return nil, err
	}
	return &BasicLogin{
		svc: svc, username: username,
		usernameHash: sha256.Sum256([]byte(username)), passwordHash: hash,
	}, nil
}

func clientIPFromRequest(r *http.Request) string {
	if r == nil {
		return ""
	}
	if host, _, err := net.SplitHostPort(strings.TrimSpace(r.RemoteAddr)); err == nil && host != "" {
		return host
	}
	return strings.TrimSpace(r.RemoteAddr)
}

func (b *BasicLogin) retryAfter(now time.Time) int {
	return b.retryAfterFor(now, "default", "")
}

// retryAfterFor enforces a per-IP and per-account login failure budget rather
// than a single global counter so brute-forcing one account from one IP never
// locks out unrelated users.
func (b *BasicLogin) retryAfterFor(now time.Time, ip, username string) int {
	b.mu.Lock()
	defer b.mu.Unlock()
	if b.buckets == nil {
		b.buckets = make(map[string]*loginWindow)
	}
	var keys []string
	if ip != "" {
		keys = append(keys, "ip:"+ip)
	}
	if u := strings.ToLower(strings.TrimSpace(username)); u != "" {
		keys = append(keys, "acct:"+u)
	}
	if len(keys) == 0 {
		keys = []string{"default"}
	}
	maxRetry := 0
	for _, k := range keys {
		w := b.buckets[k]
		if w == nil || !now.Before(w.start.Add(time.Minute)) {
			continue
		}
		if w.attempts >= 10 {
			sec := int((w.start.Add(time.Minute).Sub(now) + time.Second - 1) / time.Second)
			if sec < 1 {
				sec = 1
			}
			if sec > maxRetry {
				maxRetry = sec
			}
		}
	}
	if maxRetry > 0 {
		return maxRetry
	}
	// Bound map size against high-cardinality IP/username floods.
	if len(b.buckets) >= 8192 {
		for k, w := range b.buckets {
			if !now.Before(w.start.Add(time.Minute)) {
				delete(b.buckets, k)
			}
		}
	}
	for _, k := range keys {
		w := b.buckets[k]
		if w == nil || !now.Before(w.start.Add(time.Minute)) {
			b.buckets[k] = &loginWindow{start: now, attempts: 1}
			b.window = now
		} else {
			w.attempts++
		}
	}
	return 0
}

func (b *BasicLogin) ServeHTTP(w http.ResponseWriter, r *http.Request) {
	w.Header().Set("Cache-Control", "no-store")
	if r.Method != http.MethodPost {
		w.Header().Set("Allow", http.MethodPost)
		writeErr(w, http.StatusMethodNotAllowed, types.ErrCodeMethodNotAllowed, "method not allowed")
		return
	}
	if !CSRFHeaderOK(r) {
		writeErr(w, http.StatusForbidden, types.ErrCodeCSRF, "missing X-Requested-With header")
		return
	}
	fail := func() { writeErr(w, http.StatusUnauthorized, types.ErrCodeAuthFailed, "invalid username or password") }
	username, password, ok := r.BasicAuth()
	if seconds := b.retryAfterFor(time.Now(), clientIPFromRequest(r), username); seconds > 0 {
		w.Header().Set("Retry-After", strconv.Itoa(seconds))
		writeErr(w, http.StatusTooManyRequests, types.ErrCodeTooMany, "too many login attempts; try again later")
		return
	}
	if !ok || len(username) > 254 || len(password) > 72 {
		fail()
		return
	}
	u, err := b.svc.st.GetUserByUsername(r.Context(), username)
	if err != nil && !errors.Is(err, store.ErrNotFound) {
		writeErr(w, http.StatusInternalServerError, types.ErrCodeInternal, "user lookup failed")
		return
	}
	hash := b.passwordHash
	if u != nil {
		hash = []byte(u.PasswordHash)
	}
	if bcrypt.CompareHashAndPassword(hash, []byte(password)) != nil {
		fail()
		return
	}
	if u == nil {
		usernameHash := sha256.Sum256([]byte(username))
		if b.username == "" || subtle.ConstantTimeCompare(usernameHash[:], b.usernameHash[:]) != 1 {
			fail()
			return
		}
		u, err = b.svc.st.BootstrapAdminUser(r.Context(), username, url.QueryEscape(username)+"@basic.localhost", string(b.passwordHash))
		if err != nil {
			writeErr(w, http.StatusInternalServerError, types.ErrCodeInternal, "administrator initialization failed")
			return
		}
		if u.Username != username || bcrypt.CompareHashAndPassword([]byte(u.PasswordHash), []byte(password)) != nil {
			fail()
			return
		}
	}
	if u != nil && u.SuspendedAt != nil {
		writeErr(w, http.StatusForbidden, types.ErrCodeTenantSuspended, "account suspended")
		return
	}
	raw, err := b.svc.createSession(r.Context(), u.ID, u.PasswordHash)
	if errors.Is(err, store.ErrConflict) {
		fail()
		return
	}
	if err != nil {
		writeErr(w, http.StatusInternalServerError, types.ErrCodeInternal, "session failed")
		return
	}
	b.svc.setSessionCookie(w, raw)
	w.Header().Set("Content-Type", "application/json")
	_ = json.NewEncoder(w).Encode(map[string]bool{"ok": true})
}
