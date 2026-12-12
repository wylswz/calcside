package net

import (
	"context"
	"errors"
	gonet "net"
	"net/http"
	"net/http/httptest"
	"strings"
	"sync/atomic"
	"testing"

	"go.starlark.net/starlark"

	"calcside/internal/capability"
	"calcside/internal/hostmatch"
)

func TestMandatorySSRFAndExpandedCIDRs(t *testing.T) {
	// Even with an explicit empty policy list, private/loopback/metadata/GCP-VIP/Teredo/NAT64 are blocked.
	f := Factory()
	vcfg, err := f.Validate([]byte(`{}`), capability.ServerLimits{})
	if err != nil {
		t.Fatal(err)
	}
	v := vcfg.(validated)
	c := &client{cfg: v.Config, allowCIDRs: v.allowCIDRs}

	blockedIPs := []string{
		"127.0.0.1",
		"::1",
		"10.0.0.1",
		"172.16.0.1",
		"192.168.1.1",
		"169.254.169.254",
		"::ffff:169.254.169.254",
		"::ffff:127.0.0.1",
		"199.36.153.4",
		"199.36.153.8",
		"100.64.0.1",
		"fd00:ec2::254",
		"fe80::1",
		"fc00::1",
		"64:ff9b::169.254.169.254",
		"2001:0:4136:e378:8000:63bf:3fff:fdd2", // Teredo
	}
	for _, s := range blockedIPs {
		ip := gonet.ParseIP(s)
		if ip == nil {
			t.Fatalf("bad test IP %q", s)
		}
		if !c.blocked(ip) {
			t.Fatalf("expected IP %s to be mandatorily blocked", s)
		}
	}
	if c.blocked(gonet.ParseIP("93.184.216.34")) {
		t.Fatal("public IP 93.184.216.34 unexpectedly blocked")
	}

	// Metadata hostnames are denied at authorize() before dialing.
	for _, u := range []string{
		"http://metadata.google.internal/computeMetadata/v1/",
		"http://metadata/computeMetadata/v1/",
	} {
		var denied *capability.DeniedError
		if _, _, err := c.authorize("GET", u); !errors.As(err, &denied) {
			t.Fatalf("expected DeniedError for %s, got %v", u, err)
		}
	}

	// Unrestricted grant restricts to ports 80 and 443.
	var denied *capability.DeniedError
	if _, _, err := c.authorize("GET", "http://example.com:5432/"); !errors.As(err, &denied) {
		t.Fatalf("expected DeniedError for port 5432 on unrestricted grant, got %v", err)
	}
	if _, _, err := c.authorize("GET", "https://example.com:8443/"); !errors.As(err, &denied) {
		t.Fatalf("expected DeniedError for port 8443 on unrestricted grant, got %v", err)
	}
	if _, _, err := c.authorize("GET", "http://example.com/"); err != nil {
		t.Fatalf("port 80 on unrestricted grant denied: %v", err)
	}
	if _, _, err := c.authorize("GET", "https://example.com/"); err != nil {
		t.Fatalf("port 443 on unrestricted grant denied: %v", err)
	}

	// DNS rebinding: if any resolved address is blocked, the whole lookup is denied.
	c.resolve = func(context.Context, string) ([]gonet.IPAddr, error) {
		return []gonet.IPAddr{
			{IP: gonet.ParseIP("93.184.216.34")},
			{IP: gonet.ParseIP("169.254.169.254")},
		}, nil
	}
	c.hc = c.newHTTPClient()
	_, err = c.do(context.Background(), "GET", "http://rebind.example.com/", "", nil, "")
	if !errors.As(err, &denied) {
		t.Fatalf("DNS rebinding not denied: %v", err)
	}
}

func TestForbiddenMetadataHeadersDirectAndRedirect(t *testing.T) {
	for _, h := range []string{
		"Metadata-Flavor",
		"X-Google-Metadata-Request",
		"X-Aws-Ec2-Metadata-Token",
		"X-Aws-Ec2-Metadata-Token-Ttl-Seconds",
		"Metadata",
	} {
		d := starlark.NewDict(1)
		_ = d.SetKey(starlark.String(h), starlark.String("Google"))
		if _, err := unpackStringDict(d); err == nil {
			t.Fatalf("metadata header %q was allowed", h)
		}
	}

	// Redirect targeting metadata IP is blocked before dialing.
	_, lo, _ := gonet.ParseCIDR("127.0.0.1/32")
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		http.Redirect(w, r, "http://169.254.169.254/computeMetadata/v1/", http.StatusFound)
	}))
	defer srv.Close()
	auth := strings.TrimPrefix(srv.URL, "http://")

	f := Factory()
	vcfg, err := f.Validate([]byte(`{"allow_hosts":["`+auth+`","169.254.169.254"]}`), capability.ServerLimits{
		NetAllowCIDRs: []*gonet.IPNet{lo},
	})
	if err != nil {
		t.Fatal(err)
	}
	v := vcfg.(validated)
	c := &client{cfg: v.Config, allowCIDRs: v.allowCIDRs}
	c.rules, _ = hostmatch.ParseAll(v.AllowHosts)
	c.hc = c.newHTTPClient()

	_, err = c.do(context.Background(), "GET", srv.URL+"/start", "", nil, "")
	if err == nil {
		t.Fatal("redirect to metadata IP succeeded")
	}
}

func TestPerExecNetworkBudgets(t *testing.T) {
	_, lo, _ := gonet.ParseCIDR("127.0.0.1/32")
	var hits atomic.Int64
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		hits.Add(1)
		_, _ = w.Write([]byte("1234567890")) // 10 bytes
	}))
	defer srv.Close()
	authority := strings.TrimPrefix(srv.URL, "http://")

	gate := capability.NewGate(capability.GateOwner{InstanceID: "ins_1", UserID: "usr_1"}, nil, nil)
	f := Factory()
	vcfg, err := f.Validate([]byte(`{
		"allow_hosts": ["`+authority+`"],
		"methods": ["GET", "POST"],
		"max_requests_per_exec": 2,
		"max_upload_bytes_per_exec": 10,
		"max_total_response_bytes": 15
	}`), capability.ServerLimits{NetAllowCIDRs: []*gonet.IPNet{lo}})
	if err != nil {
		t.Fatal(err)
	}
	modVal, closer, err := f.New(vcfg, capability.InstanceEnv{Gate: gate})
	if err != nil {
		t.Fatal(err)
	}
	defer closer.Close()

	// Helper to run net.post via the Starlark module.
	runPost := func(execID, body string) error {
		gate.Arm(capability.ExecContext{ExecID: execID, InstanceID: "ins_1", UserID: "usr_1"})
		defer gate.Disarm()
		thread := &starlark.Thread{Name: "test"}
		thread.SetLocal(capability.ContextKey, context.Background())
		_, err := starlark.ExecFile(thread, "t.star", `net.post("`+srv.URL+`", body="`+body+`")`, starlark.StringDict{"net": modVal})
		return err
	}

	// Exec 1: 1st request (body=4B, resp=10B) succeeds.
	if err := runPost("exe_1", "abcd"); err != nil {
		t.Fatalf("req 1 failed: %v", err)
	}
	if hits.Load() != 1 {
		t.Fatalf("hits=%d want 1", hits.Load())
	}

	// Exec 1: upload budget exceeded (4 + 8 > 10) — denied BEFORE sending!
	gate.Arm(capability.ExecContext{ExecID: "exe_1", InstanceID: "ins_1", UserID: "usr_1"})
	thread := &starlark.Thread{Name: "test"}
	thread.SetLocal(capability.ContextKey, context.Background())
	_, err = starlark.ExecFile(thread, "t.star", `net.post("`+srv.URL+`", body="12345678")`, starlark.StringDict{"net": modVal})
	gate.Disarm()
	if err == nil || !strings.Contains(err.Error(), "upload budget") {
		t.Fatalf("expected upload budget denial, got %v", err)
	}
	if hits.Load() != 1 {
		t.Fatalf("upload budget exhaustion still sent traffic: hits=%d", hits.Load())
	}

	// Exec 1: 2nd request (body=2B, resp=10B -> cumulative 20B > 15B) denied on cumulative response budget.
	gate.Arm(capability.ExecContext{ExecID: "exe_1", InstanceID: "ins_1", UserID: "usr_1"})
	thread = &starlark.Thread{Name: "test"}
	thread.SetLocal(capability.ContextKey, context.Background())
	_, err = starlark.ExecFile(thread, "t.star", `net.post("`+srv.URL+`", body="ab")`, starlark.StringDict{"net": modVal})
	gate.Disarm()
	if err == nil || !strings.Contains(err.Error(), "response budget") {
		t.Fatalf("expected response budget denial, got %v", err)
	}
	// Response body content must never leak in the denial error.
	if strings.Contains(err.Error(), "1234567890") {
		t.Fatalf("response budget denial leaked body: %v", err)
	}

	// Exec 1: 3rd request denied BEFORE sending (request count 2/2).
	hitsBefore := hits.Load()
	gate.Arm(capability.ExecContext{ExecID: "exe_1", InstanceID: "ins_1", UserID: "usr_1"})
	thread = &starlark.Thread{Name: "test"}
	thread.SetLocal(capability.ContextKey, context.Background())
	_, err = starlark.ExecFile(thread, "t.star", `net.get("`+srv.URL+`")`, starlark.StringDict{"net": modVal})
	gate.Disarm()
	if err == nil || !strings.Contains(err.Error(), "request budget") {
		t.Fatalf("expected request budget denial, got %v", err)
	}
	if hits.Load() != hitsBefore {
		t.Fatalf("request budget exhaustion still sent traffic: %d -> %d", hitsBefore, hits.Load())
	}

	// Exec 2: fresh execution resets budgets cleanly.
	if err := runPost("exe_2", "ok"); err != nil {
		t.Fatalf("new exec should reset budget, got %v", err)
	}
}
