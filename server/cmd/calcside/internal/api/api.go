// Package api implements the REST API on Gin with handlers generated
// from api/openapi.yaml (see cmd/calcside/internal/api/gen). Route registration is
// contract-driven; the strict server implementation lives in impl.go.
package api

//go:generate go tool oapi-codegen -config ../../../../../api/oapi-server.yaml ../../../../../api/openapi.yaml

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"io"
	"io/fs"
	"log/slog"
	"mime"
	"net"
	"net/http"
	"path"
	"strings"
	"time"

	"github.com/gin-gonic/gin"

	"calcside/cmd/calcside/internal/api/dto"
	"calcside/cmd/calcside/internal/api/gen"
	"calcside/cmd/calcside/internal/artifact"
	"calcside/cmd/calcside/internal/auth"
	"calcside/cmd/calcside/internal/guardrails"
	mcpapi "calcside/cmd/calcside/internal/mcp"
	"calcside/cmd/calcside/internal/service/access"
	adminsvc "calcside/cmd/calcside/internal/service/admin"
	"calcside/cmd/calcside/internal/service/application"
	auditsvc "calcside/cmd/calcside/internal/service/audit"
	"calcside/cmd/calcside/internal/service/catalog"
	"calcside/cmd/calcside/internal/service/iam"
	llmprovidersvc "calcside/cmd/calcside/internal/service/llmprovider"
	modsvc "calcside/cmd/calcside/internal/service/module"
	policysvc "calcside/cmd/calcside/internal/service/policy"
	runsvc "calcside/cmd/calcside/internal/service/run"
	"calcside/cmd/calcside/internal/service/sandbox"
	"calcside/cmd/calcside/internal/service/vault"
	workspacesvc "calcside/cmd/calcside/internal/service/workspace"
	"calcside/internal/observability"
	"calcside/internal/store"
	"calcside/internal/types"
)

const maxBodyBytes = 1 << 20

// Deps wires the API.
type Deps struct {
	IAM         *iam.Service
	Vault       *vault.Service
	Policy      *policysvc.Service
	LLMProvider *llmprovidersvc.Service
	Audit       *auditsvc.Service
	Catalog     *catalog.Service
	Sandbox     *sandbox.Service
	Application *application.Service
	Module      *modsvc.Service
	Run         *runsvc.Service
	Workspace   *workspacesvc.Service
	Admin       *adminsvc.Service
	Access      *access.Checker
	Previews    *ArtifactPreviews
	RateLimits  *RateLimitSet
	// Render is the optional calcside-render client for MCP images
	// (EP-0024); nil disables image output.
	Render mcpapi.Renderer

	Auth           *auth.Service
	Basic          *auth.BasicLogin
	Web            fs.FS       // static files served at /; nil for now
	GoogleEnabled  bool        // reported by /api/v1/auth/config
	Dev            bool        // anonymous dev mode
	Anonymous      *store.User // dev-mode anonymous principal's user
	TrustedProxies []*net.IPNet
	ReadyCheck     func(context.Context) error
}

func writeJSON(w http.ResponseWriter, status int, v any) {
	w.Header().Set("Content-Type", "application/json")
	w.WriteHeader(status)
	_ = json.NewEncoder(w).Encode(v)
}

func writeErr(w http.ResponseWriter, status int, code types.APIErrorCode, msg string) {
	writeJSON(w, status, dto.ErrorEnvelope{Error: dto.APIError{Code: code, Message: msg}})
}

// correlationAndLog attaches X-Request-Id and W3C traceparent to every request
// context and response, logs structured request metadata (never cookies/tokens),
// and records HTTP operational metrics.
func correlationAndLog() gin.HandlerFunc {
	return func(c *gin.Context) {
		start := time.Now()
		ctx, reqID, _, _ := observability.ExtractOrStartTrace(c.Request)
		c.Request = c.Request.WithContext(ctx)
		c.Writer.Header().Set(observability.HeaderRequestID, reqID)
		if tp := observability.Traceparent(ctx); tp != "" {
			c.Writer.Header().Set(observability.HeaderTraceparent, tp)
		}
		c.Next()
		dur := time.Since(start)
		observability.DefaultMetrics.ObserveHTTP("api", c.Request.Method, c.Writer.Status(), dur)
		slog.InfoContext(ctx, "http", "method", c.Request.Method, "path", c.Request.URL.Path,
			"status", c.Writer.Status(), "dur_ms", dur.Milliseconds())
	}
}

// redactingRecovery replaces gin.Recovery() so panics NEVER dump raw Cookie or
// Authorization headers to stderr and always return a sanitized 500 with request_id.
func redactingRecovery() gin.HandlerFunc {
	return func(c *gin.Context) {
		defer func() {
			if rec := recover(); rec != nil {
				ctx := c.Request.Context()
				reqID := observability.RequestIDFromContext(ctx)
				slog.ErrorContext(ctx, "panic recovered",
					"method", c.Request.Method,
					"path", c.Request.URL.Path,
					"panic", rec,
				)
				writeErr(c.Writer, http.StatusInternalServerError, types.ErrCodeInternal, sanitizedInternalMessage(reqID))
				c.Abort()
			}
		}()
		c.Next()
	}
}

// authMiddleware resolves the principal (bearer > cookie > anonymous in
// dev mode) and enforces CSRF on cookie/anonymous mutations. Anonymous
// principals get the dev anonymous user; requests stay unauthenticated
// when there is no credential and no dev mode.
func (d Deps) authMiddleware() gin.HandlerFunc {
	return func(c *gin.Context) {
		if c.Request.Method == http.MethodGet && c.Request.URL.Path == "/api/v1/auth/config" {
			c.Next()
			return
		}
		// Interrupt resume accepts its bound token via Authorization: Bearer
		// or in the JSON request body ({"token": "...", "event": {...}} or
		// {"token": "...", ...}), never in URL query strings.
		resume := strings.HasPrefix(c.Request.URL.Path, "/api/v1/interrupts/") &&
			strings.HasSuffix(c.Request.URL.Path, "/resume")
		if resume {
			if c.Request.URL.Query().Has("token") {
				writeErr(c.Writer, http.StatusBadRequest, types.ErrCodeBadRequest, "resume tokens in URL query strings are not supported; pass Authorization: Bearer or a JSON body token")
				c.Abort()
				return
			}
			if !hasBearer(c.Request) && c.Request.Body != nil {
				const maxResumePeek = 64<<10 + 1024
				rawBody, rerr := io.ReadAll(io.LimitReader(c.Request.Body, maxResumePeek+1))
				if rerr == nil {
					bodyToRestore := rawBody
					if len(rawBody) <= maxResumePeek {
						var obj map[string]json.RawMessage
						if json.Unmarshal(rawBody, &obj) == nil && obj != nil {
							if rawTok, ok := obj["token"]; ok {
								var tok string
								if json.Unmarshal(rawTok, &tok) == nil && strings.TrimSpace(tok) != "" {
									r := c.Request.Clone(c.Request.Context())
									r.Header.Set("Authorization", "Bearer "+tok)
									delete(obj, "token")
									if rawEv, hasEv := obj["event"]; hasEv && len(obj) == 1 {
										bodyToRestore = rawEv
									} else if rewritten, merr := json.Marshal(obj); merr == nil {
										bodyToRestore = rewritten
									}
									c.Request = r
								}
							}
						}
					}
					c.Request.Body = io.NopCloser(bytes.NewReader(bodyToRestore))
					c.Request.ContentLength = int64(len(bodyToRestore))
				}
			}
		}
		p, err := d.Auth.Resolve(c.Request.Context(), c.Request)
		if err != nil {
			if errors.Is(err, auth.ErrUserSuspended) || errors.Is(err, auth.ErrWorkspaceSuspended) {
				writeErr(c.Writer, http.StatusForbidden, types.ErrCodeTenantSuspended, err.Error())
				c.Abort()
				return
			}
			if errors.Is(err, auth.ErrWorkspaceForbidden) {
				writeErr(c.Writer, http.StatusForbidden, types.ErrCodeForbidden, err.Error())
				c.Abort()
				return
			}
			if errors.Is(err, auth.ErrWorkspaceNotFound) {
				writeErr(c.Writer, http.StatusNotFound, types.ErrCodeNotFound, err.Error())
				c.Abort()
				return
			}
			// Dev mode: a stale session cookie from an earlier
			// database is not a credential failure — downgrade to
			// anonymous and clear it. A wrong bearer token is an
			// explicit credential and still 401s.
			if d.Dev && !hasBearer(c.Request) {
				d.Auth.ClearSessionCookie(c.Writer)
			} else {
				writeErr(c.Writer, http.StatusUnauthorized, types.ErrCodeUnauthorized, err.Error())
				c.Abort()
				return
			}
		}
		if p == nil && d.Dev && d.Anonymous != nil {
			p = &auth.Principal{User: d.Anonymous, Kind: types.AuthAnonymous}
			hint, herr := auth.WorkspaceHint(c.Request)
			if herr == nil {
				herr = d.Auth.ResolveActiveWorkspace(c.Request.Context(), p, hint)
			}
			if herr != nil {
				if errors.Is(herr, auth.ErrWorkspaceForbidden) {
					writeErr(c.Writer, http.StatusForbidden, types.ErrCodeForbidden, herr.Error())
				} else {
					writeErr(c.Writer, http.StatusNotFound, types.ErrCodeNotFound, auth.ErrWorkspaceNotFound.Error())
				}
				c.Abort()
				return
			}
		}
		if p != nil && auth.NeedsCSRF(p) &&
			c.Request.Method != http.MethodGet && c.Request.Method != http.MethodHead {
			if !auth.CSRFHeaderOK(c.Request) {
				writeErr(c.Writer, http.StatusForbidden, types.ErrCodeCSRF, "missing X-Requested-With header")
				c.Abort()
				return
			}
		}
		if p != nil {
			c.Request = c.Request.WithContext(auth.WithPrincipal(c.Request.Context(), p))
		}
		c.Next()
	}
}

// bodyLimit caps mutating request bodies like the old handlers did:
// 1MB everywhere, except /exec which allows the 256KB code plus slack.
func bodyLimit() gin.HandlerFunc {
	return func(c *gin.Context) {
		if c.Request.Method == http.MethodGet || c.Request.Method == http.MethodHead {
			c.Next()
			return
		}
		limit := int64(maxBodyBytes)
		// Module create/patch/validate bodies carry UTF-8 source maps:
		// the 1MiB decoded tree can escape to ~6MiB JSON; add framing
		// slack for keys/braces. Other module routes keep the 1MiB cap.
		if strings.HasPrefix(c.Request.URL.Path, "/api/v1/modules") {
			isModuleBody := c.Request.Method == http.MethodPost && strings.HasSuffix(c.Request.URL.Path, "/modules") ||
				c.Request.Method == http.MethodPost && strings.HasSuffix(c.Request.URL.Path, "/validate") ||
				c.Request.Method == http.MethodPatch
			if isModuleBody {
				limit = 6<<20 + 256<<10
			}
		}
		if strings.HasSuffix(c.Request.URL.Path, "/exec") {
			limit = sandbox.MaxCodeBytes + 1024
		}
		if strings.HasSuffix(c.Request.URL.Path, "/resume") {
			limit = 64<<10 + 1024
		}
		c.Request.Body = http.MaxBytesReader(c.Writer, c.Request.Body, limit)
		c.Next()
	}
}

// Handler builds the Gin engine: contract routes via the generated
// strict handler, raw auth routes, static SPA.
func Handler(d Deps) http.Handler {
	// All dependencies are programmer-supplied; a missing one is a
	// wiring bug, so fail fast instead of panicking mid-request.
	for _, dep := range []struct {
		name string
		ok   bool
	}{
		{"IAM", d.IAM != nil},
		{"Vault", d.Vault != nil},
		{"Policy", d.Policy != nil},
		{"LLMProvider", d.LLMProvider != nil},
		{"Audit", d.Audit != nil},
		{"Catalog", d.Catalog != nil},
		{"Sandbox", d.Sandbox != nil},
		{"Access", d.Access != nil},
		{"Workspace", d.Workspace != nil},
		{"Auth", d.Auth != nil},
	} {
		if !dep.ok {
			panic("api: Deps." + dep.name + " is nil")
		}
	}
	if d.Dev {
		gin.SetMode(gin.DebugMode)
	} else {
		gin.SetMode(gin.ReleaseMode)
	}
	if d.Previews == nil {
		d.Previews, _ = NewArtifactPreviews(artifact.Config{}, d.Sandbox, nil)
	}
	if d.RateLimits == nil {
		d.RateLimits = DefaultRateLimitSet()
	}
	renderClient := d.Render
	if renderClient != nil {
		renderClient = &limitedRenderer{inner: renderClient, lim: guardrails.NewConcurrencyLimiter(4)}
	}
	r := gin.New()
	r.HandleMethodNotAllowed = true
	r.Use(correlationAndLog(), redactingRecovery())

	r.GET("/readyz", func(c *gin.Context) {
		if d.ReadyCheck != nil {
			rctx, cancel := context.WithTimeout(c.Request.Context(), 2*time.Second)
			defer cancel()
			if err := d.ReadyCheck(rctx); err != nil {
				slog.WarnContext(c.Request.Context(), "readiness check failed", "err", err)
				writeErr(c.Writer, http.StatusServiceUnavailable, types.ErrCodeInternal, "not ready")
				return
			}
		}
		writeJSON(c.Writer, http.StatusOK, map[string]any{"status": "ready"})
	})

	impl := &strictImpl{d: d}
	strict := gen.NewStrictHandlerWithOptions(impl, nil, gen.StrictGinServerOptions{
		RequestErrorHandlerFunc: func(c *gin.Context, err error) {
			if strings.Contains(err.Error(), "request body too large") {
				writeErr(c.Writer, http.StatusRequestEntityTooLarge, types.ErrCodeTooLarge, "request body too large")
				return
			}
			writeErr(c.Writer, http.StatusBadRequest, types.ErrCodeBadRequest, "invalid JSON body")
		},
		HandlerErrorFunc: func(c *gin.Context, err error) {
			reqID := observability.RequestIDFromContext(c.Request.Context())
			slog.ErrorContext(c.Request.Context(), "handler error", "path", c.Request.URL.Path, "err", err)
			writeErr(c.Writer, http.StatusInternalServerError, types.ErrCodeInternal, sanitizedInternalMessage(reqID))
		},
		ResponseErrorHandlerFunc: func(c *gin.Context, err error) {
			reqID := observability.RequestIDFromContext(c.Request.Context())
			slog.ErrorContext(c.Request.Context(), "response error", "path", c.Request.URL.Path, "err", err)
			writeErr(c.Writer, http.StatusInternalServerError, types.ErrCodeInternal, sanitizedInternalMessage(reqID))
		},
	})

	api := r.Group("/")
	api.Use(d.authMiddleware(), d.rateLimitMiddleware(), bodyLimit(), d.Previews.limit())
	gen.RegisterHandlers(api, strict)

	// auth-raw: session cookie endpoints stay hand-written with bounded bodies
	// (64 KiB) and CSRF protection on cookie-authenticated mutations including logout.
	raw := r.Group("/auth")
	raw.Use(func(c *gin.Context) {
		if c.Request.Body != nil {
			c.Request.Body = http.MaxBytesReader(c.Writer, c.Request.Body, 64<<10)
		}
		c.Next()
	}, d.resolveOnly())
	raw.POST("/logout", func(c *gin.Context) {
		p := auth.FromContext(c.Request.Context())
		if (p != nil && auth.NeedsCSRF(p)) || hasSessionCookie(c.Request) {
			if !auth.CSRFHeaderOK(c.Request) {
				writeErr(c.Writer, http.StatusForbidden, types.ErrCodeCSRF, "missing X-Requested-With header")
				return
			}
		}
		d.Auth.LogoutHandler().ServeHTTP(c.Writer, c.Request)
	})
	if d.Basic != nil {
		raw.POST("/basic/login", gin.WrapH(d.Basic))
	}

	// MCP: resolve the principal without rejecting (the handler maps
	// 401/403); no session middleware means no CSRF surface.
	mcpGroup := r.Group("/mcp")
	mcpGroup.Use(d.resolveOnly(), d.rateLimitMiddleware())
	// Explicit routes only: gin rejects /*path alongside /instances/:id.
	// Empty and single-slash cover the workspace endpoint; deeper paths
	// 404 — streamable HTTP has no subpaths.
	mcpGroup.Any("/instances/:id", func(c *gin.Context) {
		mcpapi.InstanceHandler(d.Sandbox, d.Access, c.Param("id"), d.Catalog, renderClient).ServeHTTP(c.Writer, c.Request)
	})
	mcpGroup.Any("/applications/:id", func(c *gin.Context) {
		mcpapi.ApplicationHandler(d.Application, d.Access, c.Param("id"), d.Run, d.Catalog).ServeHTTP(c.Writer, c.Request)
	})
	mcpGroup.Any("", gin.WrapH(mcpapi.Handler(d.Sandbox, d.Application, d.Run, d.Catalog, renderClient)))
	mcpGroup.Any("/", gin.WrapH(mcpapi.Handler(d.Sandbox, d.Application, d.Run, d.Catalog, renderClient)))

	r.NoRoute(d.noRoute())
	return d.Previews.Wrap(r)
}

// resolveOnly attaches a principal when credentials exist but never
// rejects (used by /auth/logout).
func (d Deps) resolveOnly() gin.HandlerFunc {
	return func(c *gin.Context) {
		p, err := d.Auth.Resolve(c.Request.Context(), c.Request)
		if err == nil && p != nil {
			c.Request = c.Request.WithContext(auth.WithPrincipal(c.Request.Context(), p))
		}
		c.Next()
	}
}

func hasBearer(r *http.Request) bool {
	return strings.HasPrefix(r.Header.Get("Authorization"), "Bearer ")
}

func hasSessionCookie(r *http.Request) bool {
	c, err := r.Cookie(auth.SessionCookie)
	return err == nil && c != nil && c.Value != ""
}

// noRoute serves JSON errors under /api and the embedded SPA
// everywhere else.
func (d Deps) noRoute() gin.HandlerFunc {
	return func(c *gin.Context) {
		p := c.Request.URL.Path
		if strings.HasPrefix(p, "/api/") || strings.HasPrefix(p, "/auth/") {
			writeErr(c.Writer, http.StatusNotFound, types.ErrCodeNotFound, "not found")
			return
		}
		if c.Request.Method != http.MethodGet && c.Request.Method != http.MethodHead {
			writeErr(c.Writer, http.StatusMethodNotAllowed, types.ErrCodeMethodNotAllowed, "method not allowed")
			return
		}
		if d.Web == nil {
			writeErr(c.Writer, http.StatusNotFound, types.ErrCodeNotFound, "not found")
			return
		}
		serveSPA(c.Writer, c.Request, d.Web)
	}
}

// serveSPA serves the built web console: real files when present,
// index.html for unknown non-API GET paths (client-side routing), long
// cache for hashed assets, no-cache for index.html.
func serveSPA(w http.ResponseWriter, r *http.Request, web fs.FS) {
	upath := strings.TrimPrefix(path.Clean("/"+r.URL.Path), "/")
	serve := func(name string) bool {
		data, err := fs.ReadFile(web, name)
		if err != nil {
			return false
		}
		if name == "index.html" {
			w.Header().Set("Cache-Control", "no-cache")
		} else if strings.HasPrefix(name, "assets/") {
			w.Header().Set("Cache-Control", "public, max-age=31536000, immutable")
		}
		if ct := mime.TypeByExtension(path.Ext(name)); ct != "" {
			w.Header().Set("Content-Type", ct)
		}
		w.WriteHeader(200)
		_, _ = w.Write(data)
		return true
	}
	if upath != "index.html" {
		if st, err := fs.Stat(web, upath); err == nil && !st.IsDir() {
			if serve(upath) {
				return
			}
		}
	}
	if serve("index.html") {
		return
	}
	w.Header().Set("Content-Type", "text/plain; charset=utf-8")
	w.WriteHeader(200)
	_, _ = w.Write([]byte("calcside console not built; run `make web`\n"))
}
