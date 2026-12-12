package remote

import (
	"bytes"
	"errors"
	"net/http"
	"net/http/httptest"
	"testing"
	"time"
)

func TestReplayProtectionWindowAndFailClosed(t *testing.T) {
	key := []byte("0123456789abcdef0123456789abcdef")
	now := time.Date(2026, 7, 1, 12, 0, 0, 0, time.UTC)
	cache := NewReplayCache(4)

	body := []byte(`{"node_id":"w1"}`)
	req := httptest.NewRequest(http.MethodPost, "/internal/v1/nodes/register", bytes.NewReader(body))
	SignRequest(key, "w1", req, body, now)

	// First delivery succeeds.
	if err := VerifyRequestWithReplay(key, req, body, now, cache); err != nil {
		t.Fatalf("first delivery failed: %v", err)
	}
	// Exact replay at same timestamp fails with ErrReplay.
	if err := VerifyRequestWithReplay(key, req, body, now, cache); !errors.Is(err, ErrReplay) {
		t.Fatalf("same-time replay: got %v want ErrReplay", err)
	}
	// Replay near the end of the timestamp window still fails (no same-window cache hole).
	if err := VerifyRequestWithReplay(key, req, body, now.Add(maxClockSkew), cache); !errors.Is(err, ErrReplay) {
		t.Fatalf("end-of-window replay: got %v want ErrReplay", err)
	}
	// Past the timestamp window fails timestamp verification.
	if err := VerifyRequestWithReplay(key, req, body, now.Add(maxClockSkew+2*time.Second), cache); err == nil {
		t.Fatal("stale timestamp accepted")
	}

	// Missing nonce header is rejected when replay protection is active.
	noNonce := httptest.NewRequest(http.MethodPost, "/internal/v1/nodes/register", bytes.NewReader(body))
	noNonce.Header.Set(headerNode, "w1")
	noNonce.Header.Set(headerTime, "1782907200")
	noNonce.Header.Set(headerSig, sign(key, http.MethodPost, "/internal/v1/nodes/register", now, "", body))
	if err := VerifyRequestWithReplay(key, noNonce, body, now, cache); !errors.Is(err, ErrBadNonce) {
		t.Fatalf("missing nonce: got %v want ErrBadNonce", err)
	}

	// Cache full within live window fails closed rather than dropping live nonces.
	small := NewReplayCache(2)
	for i := 0; i < 2; i++ {
		r := httptest.NewRequest(http.MethodPost, "/internal/v1/nodes/sync", bytes.NewReader(body))
		SignRequest(key, "w1", r, body, now)
		if err := VerifyRequestWithReplay(key, r, body, now, small); err != nil {
			t.Fatalf("fill %d: %v", i, err)
		}
	}
	extra := httptest.NewRequest(http.MethodPost, "/internal/v1/nodes/sync", bytes.NewReader(body))
	SignRequest(key, "w1", extra, body, now)
	if err := VerifyRequestWithReplay(key, extra, body, now, small); !errors.Is(err, ErrReplay) {
		t.Fatalf("full live cache should fail closed with ErrReplay, got %v", err)
	}
	// After window expires, sweeping frees capacity for fresh nonces.
	later := now.Add(maxClockSkew + 2*time.Second)
	fresh := httptest.NewRequest(http.MethodPost, "/internal/v1/nodes/sync", bytes.NewReader(body))
	SignRequest(key, "w1", fresh, body, later)
	if err := VerifyRequestWithReplay(key, fresh, body, later, small); err != nil {
		t.Fatalf("fresh nonce after sweep failed: %v", err)
	}
}
