// Package net implements the "net" capability: HTTP requests gated by a
// host allowlist (empty = any host), with DNS resolution done in-process
// and connections pinned to vetted IPs to resist SSRF and DNS-rebinding
// (private/reserved addresses are blocked by the selected built-in
// policy). It also substitutes {{secrets.NAME}} placeholders
// at send time; plaintext secret values never reach the script, audit, or
// policy input.
package net

import (
	"context"
	"crypto/tls"
	"crypto/x509"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	gonet "net"
	"net/http"
	"net/url"
	"regexp"
	"sort"
	"strings"
	"sync"
	"time"

	"go.starlark.net/starlark"

	"calcside/internal/capability"
	"calcside/internal/hostmatch"
	"calcside/internal/runtime"
	"calcside/internal/secrets"
	"calcside/internal/types"
)

// Config configures one instance's net capability.
type Config struct {
	// AllowHosts bounds request hosts; empty = any host (ports 80 and 443 only).
	AllowHosts            []string           `json:"allow_hosts"`
	Methods               []types.HTTPMethod `json:"methods"`
	MaxResponseBytes      int64              `json:"max_response_bytes"`
	MaxRequestsPerExec    int                `json:"max_requests_per_exec,omitempty"`
	MaxUploadBytesPerExec int64              `json:"max_upload_bytes_per_exec,omitempty"`
	MaxTotalResponseBytes int64              `json:"max_total_response_bytes,omitempty"`
	TimeoutMs             int64              `json:"timeout_ms"`
	// RootCAs optionally overrides the TLS trust store (tests only).
	RootCAs *x509.CertPool `json:"-"`
}

const (
	defaultMaxResponse      = 10 << 20
	defaultMaxRequestsExec  = 64
	defaultMaxUploadExec    = 16 << 20
	defaultMaxTotalRespExec = 32 << 20
	defaultTimeoutMs        = 10000
	maxRedirects            = 5
)

var placeholderRe = regexp.MustCompile(`\{\{\s*secrets\.[A-Z_][A-Z0-9_]{0,63}\s*\}\}`)

type execBudget struct {
	mu            sync.Mutex
	execID        string
	requests      int
	uploadBytes   int64
	responseBytes int64
}

type client struct {
	cfg        Config
	rules      []hostmatch.Rule
	allowHTTP  bool
	allowCIDRs []*gonet.IPNet
	secrets    *secrets.Set
	gate       *capability.Gate
	budget     *execBudget
	budgetOnce sync.Once
	hc         *http.Client
	resolve    func(context.Context, string) ([]gonet.IPAddr, error)
}

func (c *client) execBudget() *execBudget {
	c.budgetOnce.Do(func() {
		if c.budget == nil {
			c.budget = &execBudget{}
		}
	})
	return c.budget
}

// blocked reports whether ip must not be dialed: private, loopback,
// link-local, cloud-metadata and special-use addresses are ALWAYS blocked
// regardless of instance policy selection; only operator-configured
// --net-allow-cidrs may exempt specific ranges.
func (c *client) blocked(ip gonet.IP) bool {
	if ip == nil {
		return true
	}
	return !inCIDRs(c.allowCIDRs, ip) && isBlockedIP(ip)
}

func (c *client) currentExecID() string {
	if c.gate != nil {
		if id := c.gate.ExecID(); id != "" {
			return id
		}
	}
	return "_default"
}

func (c *client) maxRequestsPerExec() int {
	if c.cfg.MaxRequestsPerExec > 0 {
		return c.cfg.MaxRequestsPerExec
	}
	return defaultMaxRequestsExec
}

func (c *client) maxUploadBytesPerExec() int64 {
	if c.cfg.MaxUploadBytesPerExec > 0 {
		return c.cfg.MaxUploadBytesPerExec
	}
	return defaultMaxUploadExec
}

func (c *client) maxTotalResponseBytesPerExec() int64 {
	if c.cfg.MaxTotalResponseBytes > 0 {
		return c.cfg.MaxTotalResponseBytes
	}
	return defaultMaxTotalRespExec
}

// reserveBudget atomically checks and reserves per-exec request count and
// upload bytes BEFORE any network traffic is sent. If any budget (including
// already-exhausted cumulative response bytes) is exceeded, it returns a
// DeniedError with audit-safe counters and never increments usage.
func (c *client) reserveBudget(uploadBytes int64) error {
	eid := c.currentExecID()
	maxReq := c.maxRequestsPerExec()
	maxUp := c.maxUploadBytesPerExec()
	maxResp := c.maxTotalResponseBytesPerExec()

	b := c.execBudget()
	b.mu.Lock()
	defer b.mu.Unlock()
	if b.execID != eid {
		b.execID = eid
		b.requests = 0
		b.uploadBytes = 0
		b.responseBytes = 0
	}
	if b.requests+1 > maxReq {
		return &capability.DeniedError{
			Hook: "net", Phase: types.PhaseBefore,
			Reason: fmt.Sprintf("net: per-exec request budget exceeded (%d/%d)", b.requests, maxReq),
		}
	}
	if b.uploadBytes+uploadBytes > maxUp {
		return &capability.DeniedError{
			Hook: "net", Phase: types.PhaseBefore,
			Reason: fmt.Sprintf("net: per-exec upload budget exceeded (%d/%d bytes)", b.uploadBytes+uploadBytes, maxUp),
		}
	}
	if b.responseBytes >= maxResp {
		return &capability.DeniedError{
			Hook: "net", Phase: types.PhaseBefore,
			Reason: fmt.Sprintf("net: per-exec response budget exceeded (%d/%d bytes)", b.responseBytes, maxResp),
		}
	}
	b.requests++
	b.uploadBytes += uploadBytes
	return nil
}

// chargeResponseBytes accounts response bytes against the per-exec cumulative
// budget and returns a DeniedError if exceeded.
func (c *client) chargeResponseBytes(n int64) error {
	if n <= 0 {
		return nil
	}
	eid := c.currentExecID()
	maxResp := c.maxTotalResponseBytesPerExec()

	b := c.execBudget()
	b.mu.Lock()
	defer b.mu.Unlock()
	if b.execID != eid {
		b.execID = eid
		b.requests = 0
		b.uploadBytes = 0
		b.responseBytes = 0
	}
	if b.responseBytes+n > maxResp {
		b.responseBytes = maxResp
		return &capability.DeniedError{
			Hook: "net", Phase: types.PhaseAfter,
			Reason: fmt.Sprintf("net: per-exec response budget exceeded (%d bytes max)", maxResp),
		}
	}
	b.responseBytes += n
	return nil
}

func (c *client) remainingResponseBytes() int64 {
	eid := c.currentExecID()
	maxResp := c.maxTotalResponseBytesPerExec()

	b := c.execBudget()
	b.mu.Lock()
	defer b.mu.Unlock()
	if b.execID != eid {
		return maxResp
	}
	rem := maxResp - b.responseBytes
	if rem < 0 {
		return 0
	}
	return rem
}

// injectedKey carries the names of secrets injected into a request so the
// redirect checker can verify the next hop still satisfies their rules.
type injectedKeyT struct{}

var injectedKey injectedKeyT

// authorize checks method + host + port against config.
func (c *client) authorize(method, rawURL string) (host, effPort string, err error) {
	u, err := url.Parse(rawURL)
	if err != nil {
		return "", "", fmt.Errorf("net: invalid URL %q: %w", rawURL, err)
	}
	if u.Scheme != "http" && u.Scheme != "https" {
		return "", "", fmt.Errorf("net: unsupported scheme in URL %q", rawURL)
	}
	host = u.Hostname()
	if host == "" {
		return "", "", fmt.Errorf("net: empty host in URL %q", rawURL)
	}
	lowerHost := strings.ToLower(strings.TrimSuffix(host, "."))
	if lowerHost == "metadata.google.internal" || lowerHost == "metadata" || strings.HasSuffix(lowerHost, ".metadata.google.internal") {
		return "", "", &capability.DeniedError{Hook: "policy", Phase: types.PhaseBefore,
			Reason: fmt.Sprintf("policy %s: net: metadata host %q is forbidden", runtime.BlockPrivateNetworkPolicy, host)}
	}
	effPort = u.Port()
	if effPort == "" {
		if u.Scheme == "https" {
			effPort = "443"
		} else {
			effPort = "80"
		}
	}

	m, err := types.ParseHTTPMethod(method)
	if err != nil {
		return "", "", fmt.Errorf("net: %w", err)
	}
	ok := false
	for _, cm := range c.cfg.Methods {
		if cm == m {
			ok = true
			break
		}
	}
	if !ok {
		return "", "", &capability.DeniedError{Hook: "net", Phase: types.PhaseBefore,
			Reason: fmt.Sprintf("net: method %s not in methods %v", m, c.cfg.Methods)}
	}
	// Empty allow_hosts = unrestricted at the host-name layer, but still
	// restricted to standard HTTP(S) ports 80 and 443; the dialer always
	// enforces mandatory private/metadata blocking.
	if len(c.rules) == 0 {
		if effPort != "80" && effPort != "443" {
			return "", "", &capability.DeniedError{Hook: "net", Phase: types.PhaseBefore,
				Reason: fmt.Sprintf("net: port %s not allowed for unrestricted grant (only 80 and 443)", effPort)}
		}
		return host, effPort, nil
	}
	for i := range c.rules {
		if c.rules[i].Matches(host, effPort) {
			return host, effPort, nil
		}
	}
	return "", "", &capability.DeniedError{Hook: "net", Phase: types.PhaseBefore,
		Reason: fmt.Sprintf("net: host %q (port %s) not in allow_hosts", host, effPort)}
}

// blockedCIDRs are IP ranges never dialed unless explicitly exempted by
// operator --net-allow-cidrs. Covers RFC1918/link-local/metadata, GCP
// Private/Restricted Google Access VIPs, NAT64, Teredo, 6to4, ULA, CGNAT,
// and special-use networks.
var blockedCIDRs = func() []*gonet.IPNet {
	var out []*gonet.IPNet
	for _, c := range []string{
		"0.0.0.0/8",         // "this host"
		"100.64.0.0/10",     // CGNAT (RFC 6598)
		"169.254.0.0/16",    // IPv4 link-local & cloud metadata (169.254.169.254)
		"192.0.0.0/24",      // IETF protocol assignments
		"192.0.2.0/24",      // TEST-NET-1
		"192.88.99.0/24",    // 6to4 relay anycast
		"198.18.0.0/15",     // benchmarking
		"198.51.100.0/24",   // TEST-NET-2
		"199.36.153.4/30",   // GCP Restricted Google APIs VIP
		"199.36.153.8/30",   // GCP Private Google Access VIP
		"203.0.113.0/24",    // TEST-NET-3
		"240.0.0.0/4",       // reserved incl. broadcast
		"64:ff9b::/96",      // well-known NAT64
		"64:ff9b:1::/48",    // local-use NAT64
		"2001::/32",         // Teredo
		"2002::/16",         // 6to4
		"fc00::/7",          // IPv6 unique local
		"fe80::/10",         // IPv6 link-local
		"fd00:ec2::254/128", // AWS IMDSv2 IPv6
	} {
		_, n, err := gonet.ParseCIDR(c)
		if err == nil {
			out = append(out, n)
		}
	}
	return out
}()

// isBlockedIP reports whether ip is in a range that must never be dialed
// when the built-in network policy is selected (SSRF/rebinding protection).
func isBlockedIP(ip gonet.IP) bool {
	if ip == nil {
		return true
	}
	if ip.IsPrivate() || ip.IsLoopback() || ip.IsLinkLocalUnicast() ||
		ip.IsLinkLocalMulticast() || ip.IsUnspecified() || ip.IsMulticast() {
		return true
	}
	// Normalize IPv4-mapped IPv6 before CIDR checks.
	if v4 := ip.To4(); v4 != nil {
		ip = v4
	}
	for _, n := range blockedCIDRs {
		if n.Contains(ip) {
			return true
		}
	}
	return false
}

// pinningTransport resolves DNS itself, refuses disallowed addresses for
// domain-name hosts, and dials the vetted IP directly.
func (c *client) transport() *http.Transport {
	dialer := &gonet.Dialer{Timeout: c.timeout()}
	resolve := c.resolve
	if resolve == nil {
		resolve = gonet.DefaultResolver.LookupIPAddr
	}
	return &http.Transport{
		DialContext: func(ctx context.Context, network, addr string) (gonet.Conn, error) {
			hostPort, port, err := gonet.SplitHostPort(addr)
			if err != nil {
				return nil, fmt.Errorf("net: bad dial address %q: %w", addr, err)
			}
			if ip := gonet.ParseIP(hostPort); ip != nil {
				// IP-literal hosts obey the same selected network policy
				// as addresses obtained by resolving a domain name.
				if err := c.checkAddresses(hostPort, []gonet.IPAddr{{IP: ip}}); err != nil {
					return nil, err
				}
				return dialer.DialContext(ctx, network, addr)
			}
			ips, err := resolve(ctx, hostPort)
			if err != nil {
				return nil, fmt.Errorf("net: resolving %q: %w", hostPort, err)
			}
			if err := c.checkAddresses(hostPort, ips); err != nil {
				return nil, err
			}
			var lastErr error
			dialed := false
			for _, ia := range ips {
				conn, derr := dialer.DialContext(ctx, network, gonet.JoinHostPort(ia.IP.String(), port))
				if derr == nil {
					return conn, nil
				}
				lastErr, dialed = derr, true
			}
			if !dialed {
				lastErr = fmt.Errorf("net: no dialable addresses for %q", hostPort)
			}
			return nil, lastErr
		},
		TLSClientConfig: &tls.Config{MinVersion: tls.VersionTLS12, RootCAs: c.cfg.RootCAs},
	}
}

func (c *client) checkAddresses(host string, ips []gonet.IPAddr) error {
	for _, ia := range ips {
		if c.blocked(ia.IP) {
			return &capability.DeniedError{
				Hook: "policy", Phase: types.PhaseBefore,
				Reason: fmt.Sprintf("policy %s: net: host %q has disallowed address %s", runtime.BlockPrivateNetworkPolicy, host, ia.IP),
			}
		}
	}
	return nil
}

func (c *client) timeout() time.Duration {
	ms := c.cfg.TimeoutMs
	if ms <= 0 {
		ms = defaultTimeoutMs
	}
	return time.Duration(ms) * time.Millisecond
}

// newHTTPClient builds the single client for the instance lifetime.
func (c *client) newHTTPClient() *http.Client {
	tr := c.transport()
	tr.IdleConnTimeout = 30 * time.Second
	tr.MaxIdleConnsPerHost = 4
	tr.ResponseHeaderTimeout = c.timeout()
	tr.Proxy = nil
	return &http.Client{
		Timeout:   c.timeout(),
		Transport: tr,
		CheckRedirect: func(req *http.Request, via []*http.Request) error {
			if len(via) >= maxRedirects {
				return fmt.Errorf("net: too many redirects (max %d)", maxRedirects)
			}
			for k := range req.Header {
				if forbiddenHeaders[strings.ToLower(k)] {
					req.Header.Del(k)
					return &capability.DeniedError{Hook: "net", Phase: types.PhaseBefore,
						Reason: fmt.Sprintf("net: redirect carried forbidden header %q", k)}
				}
			}
			if _, _, err := c.authorize(req.Method, req.URL.String()); err != nil {
				return fmt.Errorf("net: redirect blocked: %w", err)
			}
			// If any secret was injected into the original request, the
			// redirect target must satisfy every secret's rules or we
			// would leak it to an arbitrary host.
			if names, ok := via[0].Context().Value(injectedKey).([]string); ok && len(names) > 0 {
				host := req.URL.Hostname()
				eff := req.URL.Port()
				if eff == "" {
					if req.URL.Scheme == "https" {
						eff = "443"
					} else {
						eff = "80"
					}
				}
				for _, n := range names {
					sec := c.secrets.Lookup(n)
					ok := sec != nil && sec.Allows(host, eff) &&
						(req.URL.Scheme == "https" || c.allowHTTP)
					if !ok {
						return fmt.Errorf("net: redirect blocked: would forward secrets to %s", host)
					}
				}
			}
			return nil
		},
	}
}

// response is what net.request returns.
type response struct {
	Status  int
	Headers map[string]string
	Body    string
}

func (c *client) redact(s string) string {
	if c.secrets == nil {
		return s
	}
	return c.secrets.Redact(s)
}

// hasPlaceholder reports whether s contains any {{secrets.X}} template.
func hasPlaceholder(s string) bool { return placeholderRe.MatchString(s) }

// urlAuthority extracts the scheme+authority part of a raw URL template.
func urlAuthority(raw string) string {
	i := strings.Index(raw, "://")
	if i < 0 {
		return raw
	}
	rest := raw[i+3:]
	if j := strings.IndexAny(rest, "/?#"); j >= 0 {
		rest = rest[:j]
	}
	return raw[:i] + "://" + rest
}

// expand resolves secret placeholders in url/headers/body, validates the
// injection policy, and returns the expanded request parts plus the names
// injected. All returned errors are value-free.
func (c *client) expand(rawURL string, headers map[string]string, body string) (string, map[string]string, string, []string, error) {
	set := c.secrets
	if set == nil {
		set = secrets.NewSet()
	}
	needExpand := hasPlaceholder(rawURL) || hasPlaceholder(body)
	if !needExpand {
		for _, v := range headers {
			if hasPlaceholder(v) {
				needExpand = true
				break
			}
		}
	}
	if !needExpand {
		return rawURL, headers, body, nil, nil
	}

	for k := range headers {
		if hasPlaceholder(k) {
			return "", nil, "", nil, fmt.Errorf("net: secret placeholders are not allowed in header names")
		}
	}

	// Template URL: placeholders replaced by "x" for parsing.
	tmpl := placeholderRe.ReplaceAllString(rawURL, "x")
	if hasPlaceholder(urlAuthority(rawURL)) {
		return "", nil, "", nil, fmt.Errorf("net: secret placeholders are not allowed in scheme/host/port")
	}
	tu, err := url.Parse(tmpl)
	if err != nil {
		return "", nil, "", nil, fmt.Errorf("net: invalid URL template: %w", err)
	}

	expURL, _, err := set.Expand(rawURL)
	if err != nil {
		return "", nil, "", nil, fmt.Errorf("net: %w", err)
	}
	eu, err := url.Parse(expURL)
	if err != nil {
		return "", nil, "", nil, fmt.Errorf("net: invalid URL after secret expansion")
	}
	// Expansion must not change the endpoint.
	if eu.Scheme != tu.Scheme || eu.Hostname() != tu.Hostname() || eu.Port() != tu.Port() {
		return "", nil, "", nil, fmt.Errorf("net: secret expansion changed URL scheme/host/port")
	}

	expHeaders := make(map[string]string, len(headers))
	for k, v := range headers {
		ev, _, err := set.Expand(v)
		if err != nil {
			return "", nil, "", nil, fmt.Errorf("net: %w", err)
		}
		expHeaders[k] = ev
	}
	expBody, _, err := set.Expand(body)
	if err != nil {
		return "", nil, "", nil, fmt.Errorf("net: %w", err)
	}

	// Union of referenced names across URL + header values + body.
	nameSet := map[string]bool{}
	pieces := append([]string{rawURL, body}, mapVals(headers)...)
	for _, s := range pieces {
		for _, n := range secrets.Refs(s) {
			nameSet[n] = true
		}
	}
	names := make([]string, 0, len(nameSet))
	for n := range nameSet {
		names = append(names, n)
	}
	sort.Strings(names)
	// per-secret target check
	host := eu.Hostname()
	effPort := eu.Port()
	if effPort == "" {
		if eu.Scheme == "https" {
			effPort = "443"
		} else {
			effPort = "80"
		}
	}
	for _, n := range names {
		sec := set.Lookup(n)
		if sec == nil {
			return "", nil, "", nil, fmt.Errorf("net: unknown secret %q", n)
		}
		if !sec.Allows(host, effPort) {
			return "", nil, "", nil, &capability.DeniedError{Hook: "net", Phase: types.PhaseBefore,
				Reason: fmt.Sprintf("net: secret %s not allowed for host %s", n, host)}
		}
		if eu.Scheme != "https" && !c.allowHTTP {
			return "", nil, "", nil, &capability.DeniedError{Hook: "net", Phase: types.PhaseBefore,
				Reason: fmt.Sprintf("net: secret %s requires https (http URL)", n)}
		}
	}
	return expURL, expHeaders, expBody, names, nil
}

func mapVals(m map[string]string) []string {
	out := make([]string, 0, len(m))
	for _, v := range m {
		out = append(out, v)
	}
	return out
}

func (c *client) do(ctx context.Context, method, rawURL, body string, headers map[string]string, contentType string) (*response, error) {
	resp, err := c.doInner(ctx, method, rawURL, body, headers, contentType)
	if err != nil {
		// Every error path is scrubbed: transport errors embed the
		// expanded URL (which may contain an injected secret).
		var denied *capability.DeniedError
		if errors.As(err, &denied) {
			return nil, &capability.DeniedError{Hook: denied.Hook, Phase: denied.Phase, Reason: c.redact(denied.Reason)}
		}
		return nil, fmt.Errorf("%s", c.redact(err.Error()))
	}
	return resp, nil
}

func (c *client) doInner(ctx context.Context, method, rawURL, body string, headers map[string]string, contentType string) (*response, error) {
	resp, err := c.openRequest(ctx, method, rawURL, body, headers, contentType)
	if err != nil {
		return nil, err
	}
	defer func() { _ = resp.Body.Close() }()
	capBytes := c.cfg.MaxResponseBytes
	if capBytes <= 0 {
		capBytes = defaultMaxResponse
	}
	remBudget := c.remainingResponseBytes()
	readCap := capBytes
	budgetCapped := false
	if remBudget < readCap {
		readCap = remBudget
		budgetCapped = true
	}
	data, err := io.ReadAll(io.LimitReader(resp.Body, readCap+1))
	if err != nil {
		return nil, fmt.Errorf("net: reading response: %w", err)
	}
	if int64(len(data)) > readCap {
		if budgetCapped {
			_ = c.chargeResponseBytes(int64(len(data)))
			return nil, &capability.DeniedError{
				Hook: "net", Phase: types.PhaseAfter,
				Reason: fmt.Sprintf("net: per-exec response budget exceeded (%d bytes max)", c.maxTotalResponseBytesPerExec()),
			}
		}
		return nil, fmt.Errorf("net: response body exceeds %d bytes", capBytes)
	}
	if err := c.chargeResponseBytes(int64(len(data))); err != nil {
		return nil, err
	}
	hdrs := map[string]string{}
	for k := range resp.Header {
		hdrs[k] = c.redact(resp.Header.Get(k))
	}
	return &response{Status: resp.StatusCode, Headers: hdrs, Body: c.redact(string(data))}, nil
}

// --- factory + binding ---

type factory struct{}

// Factory returns the capability.Factory for "net".
func Factory() capability.Factory { return factory{} }

// Op consts for net.
const (
	OpGet     types.Op = "get"
	OpPost    types.Op = "post"
	OpRequest types.Op = "request"
)

func (factory) Name() types.CapabilityName { return types.CapNet }

func (factory) Ops() []capability.OpInfo {
	return []capability.OpInfo{
		{Name: OpGet, PolicyArgs: map[string]string{"method": "string", "url": "string", "host": "string", "port": "string", "scheme": "string", "secrets": "array<string>"}, ResultMeta: map[string]string{"status": "number", "bytes": "number", "secrets_injected": "number"}, Doc: "HTTP GET; returns {status,headers,body}; supports {{secrets.NAME}} placeholders; Accept-Encoding/Range/If-Range/TE headers are rejected", Params: []string{"url", "headers"}},
		{Name: OpPost, PolicyArgs: map[string]string{"method": "string", "url": "string", "host": "string", "port": "string", "scheme": "string", "secrets": "array<string>"}, ResultMeta: map[string]string{"status": "number", "bytes": "number", "secrets_injected": "number"}, Doc: "HTTP POST; returns {status,headers,body}", Params: []string{"url", "body", "headers", "content_type"}},
		{Name: OpRequest, PolicyArgs: map[string]string{"method": "string", "url": "string", "host": "string", "port": "string", "scheme": "string", "secrets": "array<string>"}, ResultMeta: map[string]string{"status": "number", "bytes": "number", "secrets_injected": "number"}, Doc: "HTTP request with arbitrary method", Params: []string{"method", "url", "body", "headers"}},
		{Name: OpStream, PolicyArgs: map[string]string{"method": "string", "url": "string", "host": "string", "port": "string", "scheme": "string", "secrets": "array<string>", "stream_action": "string", "stream_id": "number", "stream_status": "string", "raw_bytes": "number", "pulls": "number", "bytes": "number", "status": "number"}, ResultMeta: map[string]string{"status": "number", "raw_bytes": "number", "bytes": "number", "chunks": "number", "stream_status": "string", "secrets_injected": "number", "stream_id": "number", "stream_state": "string", "pulls": "number"}, Doc: "Streaming HTTP request; returns {status,headers,body}; body is a single-execution byte stream.", Params: []string{"method", "url", "body", "headers"}},
	}
}

func (factory) ConfigFields() []capability.FieldDoc {
	return []capability.FieldDoc{
		{Name: "allow_hosts", Type: types.FieldStringList, Doc: "exact host, *.suffix wildcard, or host:port; empty = any host, subject to selected policies (builtin.block_private_network blocks private/reserved IPs when selected)", Default: []string{}},
		{Name: "methods", Type: types.FieldStringList, Doc: "permitted HTTP methods", Default: []string{"GET", "POST"}},
		{Name: "max_response_bytes", Type: types.FieldInt, Doc: "response body cap", Default: defaultMaxResponse},
		{Name: "timeout_ms", Type: types.FieldInt, Doc: "request timeout", Default: defaultTimeoutMs},
	}
}

func (factory) Validate(raw json.RawMessage, limits capability.ServerLimits) (any, error) {
	cfg := Config{Methods: []types.HTTPMethod{types.MethodGet, types.MethodPost}, MaxResponseBytes: defaultMaxResponse, TimeoutMs: defaultTimeoutMs}
	if len(raw) > 0 && string(raw) != "null" {
		if err := json.Unmarshal(raw, &cfg); err != nil {
			return nil, fmt.Errorf("net config: %w", err)
		}
	}
	for _, h := range cfg.AllowHosts {
		// Host patterns are validated here; address policy checks happen
		// at dial time, for both IP literals and resolved domain names.
		if _, err := hostmatch.Parse(h); err != nil {
			return nil, err
		}
	}
	if len(cfg.Methods) == 0 {
		cfg.Methods = []types.HTTPMethod{types.MethodGet, types.MethodPost}
	}
	if cfg.MaxResponseBytes <= 0 {
		cfg.MaxResponseBytes = defaultMaxResponse
	}
	if limits.MaxNetResponseBytes > 0 && cfg.MaxResponseBytes > limits.MaxNetResponseBytes {
		cfg.MaxResponseBytes = limits.MaxNetResponseBytes
	}
	if cfg.MaxRequestsPerExec <= 0 {
		cfg.MaxRequestsPerExec = defaultMaxRequestsExec
	}
	if limits.MaxNetRequestsPerExec > 0 && cfg.MaxRequestsPerExec > limits.MaxNetRequestsPerExec {
		cfg.MaxRequestsPerExec = limits.MaxNetRequestsPerExec
	}
	if cfg.MaxUploadBytesPerExec <= 0 {
		cfg.MaxUploadBytesPerExec = defaultMaxUploadExec
	}
	if limits.MaxNetUploadBytesPerExec > 0 && cfg.MaxUploadBytesPerExec > limits.MaxNetUploadBytesPerExec {
		cfg.MaxUploadBytesPerExec = limits.MaxNetUploadBytesPerExec
	}
	if cfg.MaxTotalResponseBytes <= 0 {
		cfg.MaxTotalResponseBytes = defaultMaxTotalRespExec
	}
	if limits.MaxNetTotalResponseBytes > 0 && cfg.MaxTotalResponseBytes > limits.MaxNetTotalResponseBytes {
		cfg.MaxTotalResponseBytes = limits.MaxNetTotalResponseBytes
	}
	if cfg.TimeoutMs <= 0 {
		cfg.TimeoutMs = defaultTimeoutMs
	}
	if limits.MaxExecTimeout > 0 && cfg.TimeoutMs > limits.MaxExecTimeout.Milliseconds() {
		cfg.TimeoutMs = limits.MaxExecTimeout.Milliseconds()
	}
	return validated{Config: cfg, allowHTTP: limits.SecretsAllowHTTP, allowCIDRs: limits.NetAllowCIDRs}, nil
}

// inCIDRs reports whether ip falls inside any of the given networks
// (IPv4-mapped addresses are normalized first).
func inCIDRs(ns []*gonet.IPNet, ip gonet.IP) bool {
	if v4 := ip.To4(); v4 != nil {
		ip = v4
	}
	for _, n := range ns {
		if n.Contains(ip) {
			return true
		}
	}
	return false
}

// validated carries the parsed config plus server policy the binding needs.
type validated struct {
	Config
	allowHTTP  bool
	allowCIDRs []*gonet.IPNet
}

func (f factory) Prompt(cfgAny any) string {
	cfg, _ := cfgAny.(validated)
	var b strings.Builder
	b.WriteString("#### `net`\n")
	b.WriteString("- HTTP requests; responses are `{status, headers, body}` dicts (access via `r[\"body\"]`).\n")
	b.WriteString(netConstraints(cfg))
	return b.String()
}

func (f factory) Help(cfgAny any) []capability.HelpEntry {
	cfg, _ := cfgAny.(validated)
	var b strings.Builder
	b.WriteString("#### `net`\n")
	for _, op := range f.Ops() {
		b.WriteString(capability.OpLine(types.CapNet, op) + "\n")
	}
	b.WriteString(netConstraints(cfg))
	out := []capability.HelpEntry{{
		Name:    string(types.CapNet),
		Summary: "HTTP requests with policy-gated hosts and methods",
		Text:    b.String(),
	}}
	for _, op := range f.Ops() {
		out = append(out, capability.OpHelpEntry(types.CapNet, op))
	}
	return out
}

func netConstraints(cfg validated) string {
	var b strings.Builder
	if len(cfg.AllowHosts) > 0 {
		fmt.Fprintf(&b, "- Allowed hosts: %s\n", strings.Join(cfg.AllowHosts, ", "))
	} else {
		b.WriteString("- Allowed hosts: any host, subject to selected policies\n")
	}
	if len(cfg.Methods) > 0 {
		methods := make([]string, len(cfg.Methods))
		for i, m := range cfg.Methods {
			methods[i] = string(m)
		}
		fmt.Fprintf(&b, "- Allowed methods: %s\n", strings.Join(methods, ", "))
	}
	b.WriteString("- Secret placeholders: put the literal `{{secrets.NAME}}` inside the URL, " +
		"a header value, or the body; the sandbox injects the real value for allowed " +
		"domains and shows `[REDACTED:NAME]` in responses.\n")
	b.WriteString("- The request headers Accept-Encoding, Range, If-Range and TE are rejected.\n")
	return b.String()
}

func (factory) New(cfgAny any, env capability.InstanceEnv) (starlark.Value, io.Closer, error) {
	v, ok := cfgAny.(validated)
	if !ok {
		return nil, nil, fmt.Errorf("net: config must come from Validate")
	}
	c := &client{cfg: v.Config, allowHTTP: v.allowHTTP, allowCIDRs: v.allowCIDRs, secrets: env.Secrets, gate: env.Gate}
	rules, err := hostmatch.ParseAll(v.AllowHosts)
	if err != nil {
		return nil, nil, err
	}
	c.rules = rules
	c.hc = c.newHTTPClient()
	return c.module(env.Gate), closer{c}, nil
}

type closer struct{ c *client }

func (cl closer) Close() error {
	cl.c.hc.CloseIdleConnections()
	return nil
}

// forbiddenHeaders are rejected in script-supplied request headers and
// redirects. Accept-Encoding/Range/If-Range/TE bypass redaction; cloud
// metadata headers prevent IMDS access across GCP, AWS, and Azure.
var forbiddenHeaders = map[string]bool{
	"accept-encoding":                      true,
	"range":                                true,
	"if-range":                             true,
	"te":                                   true,
	"metadata-flavor":                      true,
	"x-google-metadata-request":            true,
	"x-aws-ec2-metadata-token":             true,
	"x-aws-ec2-metadata-token-ttl-seconds": true,
	"metadata":                             true,
}

func unpackStringDict(v starlark.Value) (map[string]string, error) {
	if v == nil || v == starlark.None {
		return nil, nil
	}
	d, ok := v.(*starlark.Dict)
	if !ok {
		return nil, fmt.Errorf("headers must be a dict, got %s", v.Type())
	}
	out := map[string]string{}
	for _, item := range d.Items() {
		k, ok1 := item[0].(starlark.String)
		vv, ok2 := item[1].(starlark.String)
		if !ok1 || !ok2 {
			return nil, fmt.Errorf("headers must map strings to strings")
		}
		if forbiddenHeaders[strings.ToLower(string(k))] {
			return nil, fmt.Errorf("net: header %q is not allowed", string(k))
		}
		out[string(k)] = string(vv)
	}
	return out, nil
}

func respValue(r *response) starlark.Value {
	hd := starlark.NewDict(len(r.Headers))
	for k, v := range r.Headers {
		_ = hd.SetKey(starlark.String(k), starlark.String(v))
	}
	d := starlark.NewDict(3)
	_ = d.SetKey(starlark.String("status"), starlark.MakeInt(r.Status))
	_ = d.SetKey(starlark.String("headers"), hd)
	_ = d.SetKey(starlark.String("body"), starlark.String(r.Body))
	return d
}

func respMeta(r *response, nSecrets int) map[string]any {
	return map[string]any{"status": r.Status, "bytes": len(r.Body), "secrets_injected": nSecrets}
}

// secretRefs returns sorted secret names referenced by placeholders in
// url, header values, and body — for Call.Args (template is logged, never
// expanded values).
func secretRefs(rawURL string, headers map[string]string, body string) []string {
	set := map[string]bool{}
	for _, n := range secrets.Refs(rawURL) {
		set[n] = true
	}
	for _, n := range secrets.Refs(body) {
		set[n] = true
	}
	for _, v := range headers {
		for _, n := range secrets.Refs(v) {
			set[n] = true
		}
	}
	out := make([]string, 0, len(set))
	for n := range set {
		out = append(out, n)
	}
	sort.Strings(out)
	return out
}

// extractHostPort parses a URL enough to fill Call.Args; full allowlist
// authorization happens inside the gated op so denied calls are recorded.
func extractHostPort(rawURL string) (host, port string, err error) {
	u, err := url.Parse(placeholderRe.ReplaceAllString(rawURL, "x"))
	if err != nil {
		return "", "", fmt.Errorf("net: invalid URL %q: %w", rawURL, err)
	}
	return u.Hostname(), u.Port(), nil
}

func bind(c *client, gate *capability.Gate) starlark.Value {
	call := func(method, rawURL, body string, headers map[string]string, contentType string) (map[string]any, capability.OpBody, error) {
		host, port, err := extractHostPort(rawURL)
		if err != nil {
			return nil, nil, err
		}
		args := netCallArgs(method, rawURL, host, port)
		args["secrets"] = secretRefs(rawURL, headers, body)
		return args, func(ctx context.Context) (starlark.Value, map[string]any, error) {
			r, err := c.do(ctx, method, rawURL, body, headers, contentType)
			if err != nil {
				return nil, nil, err
			}
			return respValue(r), respMeta(r, len(secretRefs(rawURL, headers, body))), nil
		}, nil
	}
	return capability.Bind(types.CapNet, gate, map[types.Op]capability.Method{
		OpGet: func(args starlark.Tuple, kwargs []starlark.Tuple) (map[string]any, capability.OpBody, error) {
			var rawURL string
			var hdrs starlark.Value
			if err := starlark.UnpackArgs(string(OpGet), args, kwargs, "url", &rawURL, "headers?", &hdrs); err != nil {
				return nil, nil, err
			}
			headers, err := unpackStringDict(hdrs)
			if err != nil {
				return nil, nil, err
			}
			return call("GET", rawURL, "", headers, "")
		},
		OpPost: func(args starlark.Tuple, kwargs []starlark.Tuple) (map[string]any, capability.OpBody, error) {
			var rawURL, body, contentType string
			var hdrs starlark.Value
			contentType = "application/json"
			if err := starlark.UnpackArgs(string(OpPost), args, kwargs, "url", &rawURL, "body?", &body, "headers?", &hdrs, "content_type?", &contentType); err != nil {
				return nil, nil, err
			}
			headers, err := unpackStringDict(hdrs)
			if err != nil {
				return nil, nil, err
			}
			return call("POST", rawURL, body, headers, contentType)
		},
		OpRequest: func(args starlark.Tuple, kwargs []starlark.Tuple) (map[string]any, capability.OpBody, error) {
			var method, rawURL, body string
			var hdrs starlark.Value
			if err := starlark.UnpackArgs(string(OpRequest), args, kwargs, "method", &method, "url", &rawURL, "body?", &body, "headers?", &hdrs); err != nil {
				return nil, nil, err
			}
			if _, err := types.ParseHTTPMethod(method); err != nil {
				return nil, nil, fmt.Errorf("net: %w", err)
			}
			method = strings.ToUpper(method)
			headers, err := unpackStringDict(hdrs)
			if err != nil {
				return nil, nil, err
			}
			return call(method, rawURL, body, headers, "")
		},
	})
}

func netCallArgs(method, rawURL, host, port string) map[string]any {
	scheme := ""
	if i := strings.Index(rawURL, "://"); i > 0 {
		scheme = rawURL[:i]
	}
	return map[string]any{
		"method": method,
		"url":    rawURL,
		"host":   host,
		"port":   port,
		"scheme": scheme,
	}
}
