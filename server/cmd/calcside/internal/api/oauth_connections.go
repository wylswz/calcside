package api

import (
	"net/http"
	"net/url"
	"strings"

	"github.com/gin-gonic/gin"

	"calcside/cmd/calcside/internal/auth"
	"calcside/internal/types"
)

const connectionOAuthCallbackPath = "/api/v1/oauth/connections/callback"

func (d Deps) connectionOAuthRedirectURL(r *http.Request) string {
	origin := strings.TrimRight(d.ConsoleOrigin, "/")
	if origin == "" {
		scheme := "http"
		if r.TLS != nil || strings.EqualFold(r.Header.Get("X-Forwarded-Proto"), "https") {
			scheme = "https"
		}
		origin = scheme + "://" + r.Host
	}
	return origin + connectionOAuthCallbackPath
}

func (d Deps) registerConnectionOAuthRoutes(r *gin.Engine) {
	// Session-authenticated start & revoke endpoints (CSRF-safe: require session/dev auth, never API key).
	r.POST("/api/v1/connections/:id/oauth/start", d.authMiddleware(), func(c *gin.Context) {
		p := auth.FromContext(c.Request.Context())
		if p == nil {
			writeErr(c.Writer, http.StatusUnauthorized, types.ErrCodeUnauthorized, "authentication required")
			return
		}
		if p.ViaKey() {
			writeErr(c.Writer, http.StatusForbidden, types.ErrCodeForbidden, "oauth authorization requires a console session")
			return
		}
		if d.Connection == nil {
			writeErr(c.Writer, http.StatusServiceUnavailable, types.ErrCodeInternal, "connections unavailable")
			return
		}
		res, err := d.Connection.StartOAuth(c.Request.Context(), actorOf(p), c.Param("id"), d.connectionOAuthRedirectURL(c.Request))
		if err != nil {
			fail(err).write(c.Writer)
			return
		}
		rawJSON{http.StatusOK, res}.write(c.Writer)
	})

	r.POST("/api/v1/connections/:id/oauth/revoke", d.authMiddleware(), func(c *gin.Context) {
		p := auth.FromContext(c.Request.Context())
		if p == nil {
			writeErr(c.Writer, http.StatusUnauthorized, types.ErrCodeUnauthorized, "authentication required")
			return
		}
		if p.ViaKey() {
			writeErr(c.Writer, http.StatusForbidden, types.ErrCodeForbidden, "oauth revoke requires a console session")
			return
		}
		if d.Connection == nil {
			writeErr(c.Writer, http.StatusServiceUnavailable, types.ErrCodeInternal, "connections unavailable")
			return
		}
		conn, err := d.Connection.RevokeOAuth(c.Request.Context(), actorOf(p), c.Param("id"))
		if err != nil {
			fail(err).write(c.Writer)
			return
		}
		rawJSON{http.StatusOK, map[string]any{"connection": conn}}.write(c.Writer)
	})

	// OAuth 2.0 redirect callback from third-party provider.
	r.GET(connectionOAuthCallbackPath, d.authMiddleware(), func(c *gin.Context) {
		p := auth.FromContext(c.Request.Context())
		if p == nil || p.ViaKey() {
			writeErr(c.Writer, http.StatusUnauthorized, types.ErrCodeUnauthorized, "console session required to complete oauth")
			return
		}
		if d.Connection == nil {
			writeErr(c.Writer, http.StatusServiceUnavailable, types.ErrCodeInternal, "connections unavailable")
			return
		}
		base := strings.TrimRight(d.ConsoleOrigin, "/")
		if errParam := c.Query("error"); errParam != "" {
			q := url.Values{"oauth": {"error"}, "reason": {errParam}}
			c.Redirect(http.StatusFound, base+"/workspace/connections?"+q.Encode())
			return
		}
		_, err := d.Connection.CompleteOAuth(c.Request.Context(), actorOf(p), c.Query("state"), c.Query("code"))
		if err != nil {
			q := url.Values{"oauth": {"error"}, "reason": {err.Error()}}
			c.Redirect(http.StatusFound, base+"/workspace/connections?"+q.Encode())
			return
		}
		c.Redirect(http.StatusFound, base+"/workspace/connections?oauth=connected")
	})
}
