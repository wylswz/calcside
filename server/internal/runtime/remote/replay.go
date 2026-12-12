package remote

import (
	"crypto/rand"
	"encoding/hex"
	"errors"
	"sync"
	"time"
)

const (
	headerNonce = "X-Calcside-Nonce"

	defaultReplayMaxEntries = 65536
)

var (
	// ErrReplay indicates a signed request nonce has already been consumed
	// within its validity window.
	ErrReplay = errors.New("remote: replayed request nonce")
	// ErrBadNonce indicates a missing or malformed request nonce header.
	ErrBadNonce = errors.New("remote: missing or invalid nonce")
)

func generateNonce() string {
	var b [16]byte
	_, _ = rand.Read(b[:])
	return hex.EncodeToString(b[:])
}

func validNonce(n string) bool {
	if len(n) < 16 || len(n) > 128 {
		return false
	}
	for i := 0; i < len(n); i++ {
		c := n[i]
		if !((c >= '0' && c <= '9') || (c >= 'a' && c <= 'z') || (c >= 'A' && c <= 'Z') || c == '-' || c == '_') {
			return false
		}
	}
	return true
}

// ReplayCache tracks consumed (callerNode, nonce) pairs across the full
// timestamp acceptance window. Matching specs/quint/protocol.qnt, each entry's
// expiration is set to `ts + maxClockSkew + 1s` so cache expiration can never
// reopen a same-window replay hole before the timestamp itself becomes stale.
type ReplayCache struct {
	mu         sync.Mutex
	maxEntries int
	entries    map[string]time.Time
}

// NewReplayCache creates a bounded ReplayCache.
func NewReplayCache(maxEntries int) *ReplayCache {
	if maxEntries <= 0 {
		maxEntries = defaultReplayMaxEntries
	}
	return &ReplayCache{
		maxEntries: maxEntries,
		entries:    make(map[string]time.Time),
	}
}

// CheckAndRecord rejects duplicate (callerNode, nonce) pairs and records fresh
// ones until `reqTS + maxClockSkew + 1s`. If the cache is full even after
// sweeping expired entries, it fails closed with ErrReplay.
func (c *ReplayCache) CheckAndRecord(callerNode, nonce string, reqTS, now time.Time) error {
	if !validNonce(nonce) {
		return ErrBadNonce
	}
	key := callerNode + "\x00" + nonce
	exp := reqTS.Add(maxClockSkew + time.Second)

	c.mu.Lock()
	defer c.mu.Unlock()

	if existingExp, ok := c.entries[key]; ok {
		if now.Before(existingExp) {
			return ErrReplay
		}
		delete(c.entries, key)
	}
	if len(c.entries) >= c.maxEntries {
		for k, e := range c.entries {
			if !now.Before(e) {
				delete(c.entries, k)
			}
		}
		if len(c.entries) >= c.maxEntries {
			// Fail closed rather than evicting live-window nonces.
			return ErrReplay
		}
	}
	c.entries[key] = exp
	return nil
}
