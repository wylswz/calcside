// Package guardrails provides bounded per-tenant concurrency caps and
// per-IP + per-account/key composite rate limiting.
package guardrails

import (
	"sync"
	"time"
)

// ConcurrencyLimiter caps concurrent in-flight operations per tenant scope
// (workspace or user) so one noisy neighbor cannot exhaust global worker slots.
type ConcurrencyLimiter struct {
	limit int
	mu    sync.Mutex
	inUse map[string]int
}

// NewConcurrencyLimiter creates a per-scope limiter. A non-positive limit
// disables the cap.
func NewConcurrencyLimiter(limit int) *ConcurrencyLimiter {
	return &ConcurrencyLimiter{
		limit: limit,
		inUse: make(map[string]int),
	}
}

// Acquire reserves one slot for scope. When ok is false, the scope is already
// at its concurrency ceiling and no slot was taken.
func (l *ConcurrencyLimiter) Acquire(scope string) (release func(), ok bool) {
	if l == nil || l.limit <= 0 || scope == "" {
		return func() {}, true
	}
	l.mu.Lock()
	defer l.mu.Unlock()
	if l.inUse[scope] >= l.limit {
		return nil, false
	}
	l.inUse[scope]++
	released := false
	return func() {
		l.mu.Lock()
		defer l.mu.Unlock()
		if released {
			return
		}
		released = true
		if l.inUse[scope] <= 1 {
			delete(l.inUse, scope)
		} else {
			l.inUse[scope]--
		}
	}, true
}

// InUse returns the current active slot count for scope (useful for tests/metrics).
func (l *ConcurrencyLimiter) InUse(scope string) int {
	if l == nil {
		return 0
	}
	l.mu.Lock()
	defer l.mu.Unlock()
	return l.inUse[scope]
}

type windowEntry struct {
	windowStart time.Time
	count       int
	lastSeen    time.Time
}

// RateLimiter implements a bounded-memory fixed-window rate limiter keyed by
// arbitrary principal/IP composite keys so abuse from one source or account
// never locks out unrelated users.
type RateLimiter struct {
	limit      int
	window     time.Duration
	maxEntries int
	now        func() time.Time

	mu      sync.Mutex
	entries map[string]*windowEntry
}

// NewRateLimiter constructs a composite-key rate limiter. A non-positive limit
// or window disables limiting.
func NewRateLimiter(limit int, window time.Duration) *RateLimiter {
	return &RateLimiter{
		limit:      limit,
		window:     window,
		maxEntries: 16384,
		now:        time.Now,
		entries:    make(map[string]*windowEntry),
	}
}

// Allow checks and increments all non-empty keys atomically. If ANY key has
// exceeded the limit in the current window, Allow returns ok=false with the
// maximum Retry-After duration in seconds and does NOT increment the other keys.
func (r *RateLimiter) Allow(keys ...string) (retryAfterSec int, ok bool) {
	if r == nil || r.limit <= 0 || r.window <= 0 {
		return 0, true
	}
	now := r.now()
	r.mu.Lock()
	defer r.mu.Unlock()

	var cleanKeys []string
	for _, k := range keys {
		if k != "" {
			cleanKeys = append(cleanKeys, k)
		}
	}
	if len(cleanKeys) == 0 {
		return 0, true
	}

	// First pass: check all keys without mutating so a blocked IP doesn't burn
	// an innocent account's budget (and vice versa).
	maxRetry := 0
	for _, k := range cleanKeys {
		e, exists := r.entries[k]
		if !exists {
			continue
		}
		if !now.Before(e.windowStart.Add(r.window)) {
			continue
		}
		if e.count >= r.limit {
			rem := e.windowStart.Add(r.window).Sub(now)
			sec := int((rem + time.Second - 1) / time.Second)
			if sec < 1 {
				sec = 1
			}
			if sec > maxRetry {
				maxRetry = sec
			}
		}
	}
	if maxRetry > 0 {
		return maxRetry, false
	}

	if len(r.entries) >= r.maxEntries {
		r.evictStaleLocked(now)
	}

	// Second pass: increment all keys.
	for _, k := range cleanKeys {
		e, exists := r.entries[k]
		if !exists || !now.Before(e.windowStart.Add(r.window)) {
			r.entries[k] = &windowEntry{windowStart: now, count: 1, lastSeen: now}
			continue
		}
		e.count++
		e.lastSeen = now
	}
	return 0, true
}

func (r *RateLimiter) evictStaleLocked(now time.Time) {
	for k, e := range r.entries {
		if !now.Before(e.windowStart.Add(r.window)) {
			delete(r.entries, k)
		}
	}
	// If still over capacity under extreme cardinality attack, evict oldest entries.
	if len(r.entries) < r.maxEntries {
		return
	}
	target := r.maxEntries / 4
	removed := 0
	for k := range r.entries {
		delete(r.entries, k)
		removed++
		if removed >= target {
			break
		}
	}
}
