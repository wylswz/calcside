package api

import (
	"context"
	"fmt"
	"net"
	"net/http"
	"strconv"
	"strings"
	"time"

	"github.com/gin-gonic/gin"

	"calcside/cmd/calcside/internal/auth"
	"calcside/cmd/calcside/internal/guardrails"
	mcpapi "calcside/cmd/calcside/internal/mcp"
	"calcside/internal/types"
)

// RateLimitSet holds per-endpoint composite (per-IP + per-user/key) rate limiters.
type RateLimitSet struct {
	InstanceCreate *guardrails.RateLimiter
	Execution      *guardrails.RateLimiter
	PolicyValidate *guardrails.RateLimiter
	MCP            *guardrails.RateLimiter
}

// DefaultRateLimitSet returns bounded production defaults that allow high-throughput
// normal traffic and benchmarks while protecting against abuse from a single IP/principal.
func DefaultRateLimitSet() *RateLimitSet {
	return &RateLimitSet{
		InstanceCreate: guardrails.NewRateLimiter(120, time.Minute),
		Execution:      guardrails.NewRateLimiter(600, time.Minute),
		PolicyValidate: guardrails.NewRateLimiter(120, time.Minute),
		MCP:            guardrails.NewRateLimiter(600, time.Minute),
	}
}

func requestClientIP(r *http.Request, trustedProxies []*net.IPNet) string {
	if r == nil {
		return ""
	}
	remote := strings.TrimSpace(r.RemoteAddr)
	if host, _, err := net.SplitHostPort(remote); err == nil && host != "" {
		remote = host
	}
	if len(trustedProxies) > 0 {
		if rip := net.ParseIP(remote); rip != nil && isTrustedProxy(rip, trustedProxies) {
			if xff := strings.TrimSpace(r.Header.Get("X-Forwarded-For")); xff != "" {
				// Walk right-to-left skipping trusted proxies to find the first untrusted client IP.
				parts := strings.Split(xff, ",")
				for i := len(parts) - 1; i >= 0; i-- {
					cand := strings.TrimSpace(parts[i])
					if ip := net.ParseIP(cand); ip != nil && !isTrustedProxy(ip, trustedProxies) {
						return ip.String()
					}
				}
			}
		}
	}
	return remote
}

func isTrustedProxy(ip net.IP, cidrs []*net.IPNet) bool {
	for _, n := range cidrs {
		if n != nil && n.Contains(ip) {
			return true
		}
	}
	return false
}

func (d Deps) rateLimitMiddleware() gin.HandlerFunc {
	return func(c *gin.Context) {
		rl := d.RateLimits
		if rl == nil {
			c.Next()
			return
		}
		path := c.Request.URL.Path
		method := c.Request.Method
		var lim *guardrails.RateLimiter
		switch {
		case method == http.MethodPost && path == "/api/v1/instances":
			lim = rl.InstanceCreate
		case method == http.MethodPost && (strings.HasSuffix(path, "/exec") ||
			strings.HasSuffix(path, "/invoke") ||
			strings.HasSuffix(path, "/test") ||
			strings.HasSuffix(path, "/notebook/run")):
			lim = rl.Execution
		case method == http.MethodPost && path == "/api/v1/policies/validate":
			lim = rl.PolicyValidate
		case strings.HasPrefix(path, "/mcp"):
			lim = rl.MCP
		default:
			c.Next()
			return
		}
		if lim == nil {
			c.Next()
			return
		}
		// Only include authenticated principal keys so guessed/invalid API keys
		// never reveal key existence via rate-limit counters.
		var keys []string
		if ip := requestClientIP(c.Request, d.TrustedProxies); ip != "" {
			keys = append(keys, "ip:"+ip)
		}
		if p := auth.FromContext(c.Request.Context()); p != nil && p.User != nil {
			if p.ViaKey() && p.KeyID != "" {
				keys = append(keys, "key:"+p.KeyID)
			} else {
				keys = append(keys, "user:"+p.User.ID)
			}
		}
		if retryAfter, ok := lim.Allow(keys...); !ok {
			c.Writer.Header().Set("Retry-After", strconv.Itoa(retryAfter))
			writeErr(c.Writer, http.StatusTooManyRequests, types.ErrCodeTooMany, "rate limit exceeded; try again later")
			c.Abort()
			return
		}
		c.Next()
	}
}

type limitedRenderer struct {
	inner mcpapi.Renderer
	lim   *guardrails.ConcurrencyLimiter
}

func (r *limitedRenderer) Render(ctx context.Context, spec []byte) ([]byte, error) {
	scope := "default"
	if p := auth.FromContext(ctx); p != nil {
		if ws := p.Actor().WorkspaceID; ws != "" {
			scope = ws
		}
	}
	release, ok := r.lim.Acquire(scope)
	if !ok {
		return nil, fmt.Errorf("workspace concurrent render limit reached")
	}
	defer release()
	return r.inner.Render(ctx, spec)
}
