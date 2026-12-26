// Package api implements the REST API on Gin with handlers generated
// from api/openapi.yaml (see cmd/calcside/internal/api/gen). Route registration is
// contract-driven; the strict server implementation lives in impl.go.
package api

//go:generate go tool oapi-codegen -config ../../../../../api/oapi-server.yaml ../../../../../api/openapi.yaml

import (
	"context"
	"encoding/json"
	"io/fs"
	"log/slog"
	"mime"
	"net/http"
	"path"
	"strings"
	"time"

	"github.com/gin-gonic/gin"
	"go.opentelemetry.io/otel"
	"go.opentelemetry.io/otel/attribute"
	"go.opentelemetry.io/otel/codes"
	"go.opentelemetry.io/otel/propagation"
	"go.opentelemetry.io/otel/trace"

	"calcside/cmd/calcside/internal/api/dto"
	"calcside/cmd/calcside/internal/api/gen"
	"calcside/cmd/calcside/internal/artifact"
	"calcside/cmd/calcside/internal/auth"
	mcpapi "calcside/cmd/calcside/internal/mcp"
	"calcside/cmd/calcside/internal/service/access"
	"calcside/cmd/calcside/internal/service/application"
	auditsvc "calcside/cmd/calcside/internal/service/audit"
	"calcside/cmd/calcside/internal/service/catalog"
	computesvc "calcside/cmd/calcside/internal/service/compute"
	connectionsvc "calcside/cmd/calcside/internal/service/connection"
	"calcside/cmd/calcside/internal/service/iam"
	llmprovidersvc "calcside/cmd/calcside/internal/service/llmprovider"
	modsvc "calcside/cmd/calcside/internal/service/module"
	policysvc "calcside/cmd/calcside/internal/service/policy"
	runsvc "calcside/cmd/calcside/internal/service/run"
	"calcside/cmd/calcside/internal/service/sandbox"
	triggersvc "calcside/cmd/calcside/internal/service/trigger"
	"calcside/cmd/calcside/internal/service/vault"
	workspacesvc "calcside/cmd/calcside/internal/service/workspace"
	"calcside/internal/store"
	"calcside/internal/telemetry"
	"calcside/internal/types"
)

const maxBodyBytes = 1 << 20

// Deps wires the API.
type Deps struct {
	IAM           *iam.Service
	Vault         *vault.Service
	Policy        *policysvc.Service
	LLMProvider   *llmprovidersvc.Service
	Connection    *connectionsvc.Service
	Trigger       *triggersvc.Service
	Compute       *computesvc.Service
	Audit         *auditsvc.Service
	Catalog       *catalog.Service
	Sandbox       *sandbox.Service
	Application   *application.Service
	Module        *modsvc.Service
	Run           *runsvc.Service
	Workspace     *workspacesvc.Service
	Access        *access.Checker
	Previews      *ArtifactPreviews
	ConsoleOrigin string
	// Render is the optional calcside-render client for MCP images
	// (EP-0024); nil disables image output.
	Render mcpapi.Renderer

	Auth          *auth.Service
	Basic         *auth.BasicLogin
	Web           fs.FS       // static files served at /; nil for now
	GoogleEnabled bool        // reported by /api/v1/auth/config
	Dev           bool        // anonymous dev mode
	Anonymous     *store.User // dev-mode anonymous principal's user
}

func writeJSON(w http.ResponseWriter, status int, v any) {
	w.Header().Set("Content-Type", "application/json")
	w.WriteHeader(status)
	_ = json.NewEncoder(w).Encode(v)
}

func writeErr(w http.ResponseWriter, status int, code types.APIErrorCode, msg string) {
	writeJSON(w, status, dto.ErrorEnvelope{Error: dto.APIError{Code: code, Message: msg}})
}

// requestLogger is a slog-based access log + OpenTelemetry HTTP span
// & metric middleware (extracts W3C traceparent/tracestate and logs
// with trace correlation).
func requestLogger() gin.HandlerFunc {
	return func(c *gin.Context) {
		start := time.Now()
		ctx := otel.GetTextMapPropagator().Extract(c.Request.Context(), propagation.HeaderCarrier(c.Request.Header))
		route := c.FullPath()
		spanName := c.Request.Method
		if route != "" {
			spanName += " " + route
		}
		ctx, span := telemetry.Tracer().Start(ctx, spanName,
			trace.WithSpanKind(trace.SpanKindServer),
			trace.WithAttributes(
				attribute.String("http.request.method", c.Request.Method),
				attribute.String("http.route", route),
			),
		)
		defer span.End()
		c.Request = c.Request.WithContext(ctx)
		c.Next()
		status := c.Writer.Status()
		durMs := time.Since(start).Milliseconds()
		span.SetAttributes(attribute.Int("http.response.status_code", status))
		if status >= 500 {
			span.SetStatus(codes.Error, http.StatusText(status))
		}
		telemetry.RecordHTTPRequest(ctx, c.Request.Method, route, status, durMs)
		slog.InfoContext(ctx, "http", "method", c.Request.Method, "path", c.Request.URL.Path,
			"status", status, "dur_ms", durMs)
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
		// Interrupt resume also accepts its bound token as ?token=;
		// cookie sessions on it still need CSRF like any mutation.
		resume := strings.HasPrefix(c.Request.URL.Path, "/api/v1/interrupts/") &&
			strings.HasSuffix(c.Request.URL.Path, "/resume")
		if resume && !hasBearer(c.Request) {
			if tok := c.Request.URL.Query().Get("token"); tok != "" {
				r := c.Request.Clone(c.Request.Context())
				r.Header.Set("Authorization", "Bearer "+tok)
				c.Request = r
			}
		}
		p, err := d.Auth.Resolve(c.Request.Context(), c.Request)
		if err != nil {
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
		d.Previews, _ = NewArtifactPreviews(artifact.Config{}, d.Sandbox)
	}
	r := gin.New()
	r.HandleMethodNotAllowed = true
	r.Use(gin.Recovery(), requestLogger())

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
			writeErr(c.Writer, http.StatusInternalServerError, types.ErrCodeInternal, err.Error())
		},
		ResponseErrorHandlerFunc: func(c *gin.Context, err error) {
			writeErr(c.Writer, http.StatusInternalServerError, types.ErrCodeInternal, err.Error())
		},
	})

	api := r.Group("/")
	api.Use(d.authMiddleware(), bodyLimit(), d.Previews.limit(), captureCallerCredsHeader())
	gen.RegisterHandlers(api, strict)

	// auth-raw: session cookie endpoints stay hand-written.
	raw := r.Group("/auth")
	raw.Use(d.resolveOnly())
	raw.POST("/logout", gin.WrapH(d.Auth.LogoutHandler()))
	if d.Basic != nil {
		raw.POST("/basic/login", gin.WrapH(d.Basic))
	}
	d.registerConnectionOAuthRoutes(r)
	d.registerTriggerRoutes(r)
	d.registerComputeRoutes(r)
	d.registerAuthzRoutes(r)

	// MCP: resolve the principal without rejecting (the handler maps
	// 401/403); no session middleware means no CSRF surface.
	mcpGroup := r.Group("/mcp")
	mcpGroup.Use(d.resolveOnly())
	// Canonical layered endpoints:
	// - Authoring / Dev plane: /mcp/dev, /mcp/dev/instances/:id, /mcp/dev/applications/:id
	// - Runtime / Invoke plane: /mcp/apps (published apps as typed tools), /mcp/apps/:id
	devHandler := gin.WrapH(mcpapi.Handler(d.Sandbox, d.Application, d.Run, d.Catalog, d.Render))
	runtimeAppsHandler := gin.WrapH(mcpapi.RuntimeAppsHandler(d.Application, d.Run))
	mcpGroup.Any("/dev", devHandler)
	mcpGroup.Any("/dev/", devHandler)
	mcpGroup.Any("/dev/instances/:id", func(c *gin.Context) {
		mcpapi.InstanceHandler(d.Sandbox, d.Access, c.Param("id"), d.Catalog, d.Render).ServeHTTP(c.Writer, c.Request)
	})
	mcpGroup.Any("/dev/applications/:id", func(c *gin.Context) {
		mcpapi.ApplicationDevHandler(d.Application, d.Access, c.Param("id"), d.Run, d.Catalog).ServeHTTP(c.Writer, c.Request)
	})
	mcpGroup.Any("/apps", runtimeAppsHandler)
	mcpGroup.Any("/apps/", runtimeAppsHandler)
	mcpGroup.Any("/apps/:id", func(c *gin.Context) {
		mcpapi.RuntimeAppHandler(d.Application, d.Access, c.Param("id"), d.Run).ServeHTTP(c.Writer, c.Request)
	})
	// Backward-compatible aliases for existing clients.
	mcpGroup.Any("/instances/:id", func(c *gin.Context) {
		mcpapi.InstanceHandler(d.Sandbox, d.Access, c.Param("id"), d.Catalog, d.Render).ServeHTTP(c.Writer, c.Request)
	})
	mcpGroup.Any("/applications/:id", func(c *gin.Context) {
		mcpapi.ApplicationHandler(d.Application, d.Access, c.Param("id"), d.Run, d.Catalog).ServeHTTP(c.Writer, c.Request)
	})
	mcpGroup.Any("", devHandler)
	mcpGroup.Any("/", devHandler)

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

type callerCredsCtxKey struct{}

func captureCallerCredsHeader() gin.HandlerFunc {
	return func(c *gin.Context) {
		if raw := c.Request.Header.Get("X-Calcside-Credentials"); raw != "" {
			c.Request = c.Request.WithContext(context.WithValue(c.Request.Context(), callerCredsCtxKey{}, raw))
		}
		c.Next()
	}
}

func callerCredsHeaderFromCtx(ctx context.Context) string {
	s, _ := ctx.Value(callerCredsCtxKey{}).(string)
	return s
}

func hasBearer(r *http.Request) bool {
	return strings.HasPrefix(r.Header.Get("Authorization"), "Bearer ")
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
