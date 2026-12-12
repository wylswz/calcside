package guardrails

import (
	"testing"
	"time"
)

func TestConcurrencyLimiterIsolatesTenants(t *testing.T) {
	lim := NewConcurrencyLimiter(2)
	r1, ok := lim.Acquire("ws_a")
	if !ok {
		t.Fatal("slot 1 for ws_a should succeed")
	}
	r2, ok := lim.Acquire("ws_a")
	if !ok {
		t.Fatal("slot 2 for ws_a should succeed")
	}
	if _, ok := lim.Acquire("ws_a"); ok {
		t.Fatal("slot 3 for ws_a must be rejected")
	}
	// Another tenant still has full capacity.
	rb1, ok := lim.Acquire("ws_b")
	if !ok {
		t.Fatal("ws_b must not be starved by ws_a")
	}
	rb1()
	r1()
	r1() // idempotent release
	if got := lim.InUse("ws_a"); got != 1 {
		t.Fatalf("ws_a InUse = %d, want 1", got)
	}
	r3, ok := lim.Acquire("ws_a")
	if !ok {
		t.Fatal("ws_a should regain slot after release")
	}
	r2()
	r3()
	if got := lim.InUse("ws_a"); got != 0 {
		t.Fatalf("ws_a InUse = %d, want 0", got)
	}
}

func TestRateLimiterIsolatesPrincipalsAndIPs(t *testing.T) {
	lim := NewRateLimiter(3, time.Minute)
	now := time.Date(2026, 12, 12, 0, 0, 0, 0, time.UTC)
	lim.now = func() time.Time { return now }

	for i := 0; i < 3; i++ {
		if _, ok := lim.Allow("ip:1.2.3.4", "acct:victim"); !ok {
			t.Fatalf("attempt %d should be allowed", i+1)
		}
	}
	if sec, ok := lim.Allow("ip:1.2.3.4", "acct:victim"); ok || sec <= 0 {
		t.Fatalf("4th attempt must be blocked: sec=%d ok=%v", sec, ok)
	}
	// Legitimate user from another IP is NOT locked out!
	if _, ok := lim.Allow("ip:5.6.7.8", "acct:legit"); !ok {
		t.Fatal("unrelated user from different IP must not be locked out")
	}
	// Window reset restores capacity.
	now = now.Add(time.Minute)
	if _, ok := lim.Allow("ip:1.2.3.4", "acct:victim"); !ok {
		t.Fatal("window expiry should restore capacity")
	}
}
