package placement

import (
	"errors"
	"net"
	"testing"
)

func TestAddrBoundary(t *testing.T) {
	_, podCIDR, _ := net.ParseCIDR("10.244.0.0/16")
	b := AddrBoundary{
		AllowedCIDRs:       []*net.IPNet{podCIDR},
		AllowedDNSSuffixes: []string{".calcside-worker.calcside.svc.cluster.local"},
	}

	allowed := []string{
		"10.244.1.25:8090",
		"[10.244.2.9]:8090",
		"calcside-worker-0.calcside-worker.calcside.svc.cluster.local:8090",
	}
	for _, a := range allowed {
		if _, err := b.Validate(a); err != nil {
			t.Fatalf("expected %q allowed, got %v", a, err)
		}
	}

	rejected := []string{
		"169.254.169.254:80",
		"[fe80::1]:8090",
		"[fd00:ec2::254]:80",
		"metadata.google.internal:80",
		"127.0.0.1:8090",
		"8.8.8.8:8090",
		"192.168.1.5:8090",
		"evil-calcside-worker.calcside.svc.cluster.local:8090",
		"attacker.example.com:8090",
	}
	for _, a := range rejected {
		if _, err := b.Validate(a); !errors.Is(err, ErrAddrOutOfBoundary) {
			t.Fatalf("expected %q rejected with ErrAddrOutOfBoundary, got %v", a, err)
		}
	}

	// Even with no explicit allowlist configured, cloud metadata and link-local are blocked.
	var unconfigured AddrBoundary
	for _, a := range []string{"169.254.169.254:80", "[fe80::1]:8090", "metadata.google.internal:80"} {
		if _, err := unconfigured.Validate(a); !errors.Is(err, ErrAddrOutOfBoundary) {
			t.Fatalf("unconfigured boundary accepted %q: %v", a, err)
		}
	}
	if _, err := unconfigured.Validate("127.0.0.1:8090"); err != nil {
		t.Fatalf("unconfigured boundary rejected dev loopback: %v", err)
	}
}
