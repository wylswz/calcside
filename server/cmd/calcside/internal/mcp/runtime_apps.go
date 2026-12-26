package mcp

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"net/http"
	"strings"
	"unicode"

	"github.com/modelcontextprotocol/go-sdk/mcp"

	"calcside/cmd/calcside/internal/auth"
	"calcside/cmd/calcside/internal/service"
	"calcside/cmd/calcside/internal/service/access"
	"calcside/cmd/calcside/internal/service/application"
	"calcside/cmd/calcside/internal/service/sandbox"
	"calcside/internal/store"
	"calcside/internal/types"
)

const runtimeAppsInstructions = "Calcside runtime application gateway: each tool on this server is a published application in this workspace, exposed with its live input schema. Call any application tool directly with its input fields to invoke the published release. Draft editing, instances, publishing and workspace configuration are not available on the runtime MCP plane. If an invocation pauses on an interrupt, use list_interrupts / get_interrupt / resume_interrupt."

const runtimeSingleAppInstructions = "Calcside runtime application: this server is pinned to ONE published application. Call its typed tool directly with the application's input fields to invoke the live release, or call application_contract to inspect its published schemas and status. Draft editing, instances, publishing and deletion are not available here."

// normalizeMCPInputSchema returns a valid JSON Schema object suitable for
// mcp.Tool.InputSchema. Empty or non-object schemas fall back to
// {"type":"object"}.
func normalizeMCPInputSchema(raw json.RawMessage) json.RawMessage {
	trimmed := strings.TrimSpace(string(raw))
	if trimmed == "" || trimmed == "null" {
		return json.RawMessage(`{"type":"object"}`)
	}
	var obj map[string]any
	if err := json.Unmarshal(raw, &obj); err != nil || obj == nil {
		return json.RawMessage(`{"type":"object"}`)
	}
	if _, ok := obj["type"]; !ok {
		obj["type"] = "object"
		if b, err := json.Marshal(obj); err == nil {
			return b
		}
	}
	return raw
}

// sanitizeAppToolName converts an application name into a valid MCP tool
// identifier ([a-z0-9_], max 64 chars).
func sanitizeAppToolName(name, appID string) string {
	var b strings.Builder
	prevUnderscore := false
	for _, r := range strings.ToLower(strings.TrimSpace(name)) {
		if (r >= 'a' && r <= 'z') || (r >= '0' && r <= '9') {
			b.WriteRune(r)
			prevUnderscore = false
		} else if unicode.IsSpace(r) || r == '-' || r == '_' || r == '.' || r == '/' {
			if b.Len() > 0 && !prevUnderscore {
				b.WriteByte('_')
				prevUnderscore = true
			}
		}
	}
	slug := strings.Trim(b.String(), "_")
	if slug == "" || (slug[0] >= '0' && slug[0] <= '9') {
		fallback := strings.TrimPrefix(appID, string(store.PrefixApplication))
		if fallback == "" {
			fallback = "app"
		}
		if slug == "" {
			slug = "app_" + fallback
		} else {
			slug = "app_" + slug
		}
	}
	// Avoid colliding with built-in runtime/interrupt tool names.
	switch slug {
	case "list_interrupts", "get_interrupt", "resume_interrupt", "application_contract":
		slug = "app_" + slug
	}
	if len(slug) > 56 {
		slug = strings.TrimRight(slug[:56], "_")
	}
	return slug
}

// uniqueAppToolNames assigns a deterministic, collision-free MCP tool name
// to each application view in order.
func uniqueAppToolNames(views []*application.View) []string {
	bases := make([]string, len(views))
	counts := make(map[string]int, len(views))
	for i, v := range views {
		base := sanitizeAppToolName(v.Application.Name, v.Application.ID)
		bases[i] = base
		counts[base]++
	}
	names := make([]string, len(views))
	used := make(map[string]bool, len(views))
	for i, v := range views {
		name := bases[i]
		if counts[name] > 1 {
			suffix := strings.TrimPrefix(v.Application.ID, string(store.PrefixApplication))
			if len(suffix) > 8 {
				suffix = suffix[:8]
			}
			name = fmt.Sprintf("%s_%s", name, suffix)
		}
		for used[name] {
			name += "_1"
		}
		used[name] = true
		names[i] = name
	}
	return names
}

func publishedSchemaOf(v *application.View) json.RawMessage {
	if len(v.PublishedInputSchema) > 0 {
		return normalizeMCPInputSchema(v.PublishedInputSchema)
	}
	return normalizeMCPInputSchema(v.Application.InputSchema)
}

func publishedOutputSchemaOf(v *application.View) json.RawMessage {
	if len(v.PublishedOutputSchema) > 0 {
		return v.PublishedOutputSchema
	}
	return v.Application.OutputSchema
}

func isPublishedApp(v *application.View) bool {
	if v == nil || v.Application == nil {
		return false
	}
	return v.Application.PublishedVersion > 0 || v.ReleaseID != ""
}

func addTypedAppInvokeTool(srv *mcp.Server, apps Applications, a service.Actor, v *application.View, toolName string) {
	app := v.Application
	desc := fmt.Sprintf("Invoke published application %q (%s, v%d, status %s).", app.Name, app.ID, app.PublishedVersion, v.Status)
	schema := publishedSchemaOf(v)
	appID := app.ID
	srv.AddTool(&mcp.Tool{
		Name:        toolName,
		Title:       app.Name,
		Description: desc,
		InputSchema: schema,
	}, func(ctx context.Context, req *mcp.CallToolRequest) (*mcp.CallToolResult, error) {
		input := json.RawMessage(`{}`)
		if req != nil && req.Params != nil && len(req.Params.Arguments) > 0 {
			input = req.Params.Arguments
		}
		rv, err := apps.Invoke(ctx, a, appID, input)
		if err != nil {
			return errText(err), nil
		}
		res := text(runViewText(rv))
		res.IsError = rv.Result.Error != nil
		return res, nil
	})
}

func newRuntimeAppsServer(ctx context.Context, apps Applications, intrs Interrupts, a service.Actor) *mcp.Server {
	srv := mcp.NewServer(&mcp.Implementation{Name: "calcside-runtime-apps"}, &mcp.ServerOptions{Instructions: runtimeAppsInstructions})
	if apps != nil {
		if rows, err := apps.List(ctx, a, "", 200); err == nil {
			published := make([]*application.View, 0, len(rows))
			for _, v := range rows {
				if isPublishedApp(v) {
					published = append(published, v)
				}
			}
			names := uniqueAppToolNames(published)
			for i, v := range published {
				addTypedAppInvokeTool(srv, apps, a, v, names[i])
			}
		}
	}
	addInterruptTools(srv, intrs, a)
	return srv
}

func newRuntimeSingleAppServer(ctx context.Context, apps Applications, intrs Interrupts, a service.Actor, appID string) *mcp.Server {
	srv := mcp.NewServer(&mcp.Implementation{Name: "calcside-runtime-app"}, &mcp.ServerOptions{Instructions: runtimeSingleAppInstructions})
	if apps != nil {
		if v, err := apps.Get(ctx, a, appID); err == nil && v != nil {
			toolName := sanitizeAppToolName(v.Application.Name, v.Application.ID)
			addTypedAppInvokeTool(srv, apps, a, v, toolName)
			mcp.AddTool(srv, &mcp.Tool{
				Name:        "application_contract",
				Description: "Read this published application's contract: name, id, published version, status, input_schema and output_schema. Read-only.",
			}, func(ctx context.Context, _ *mcp.CallToolRequest, _ struct{}) (*mcp.CallToolResult, any, error) {
				cur, err := apps.Get(ctx, a, appID)
				if err != nil {
					return errText(err), nil, nil
				}
				reqs, _ := sandbox.ExtractCallerCredentialRequirements(cur.Application.Spec)
				res, err := jsonText(map[string]any{
					"id":                 cur.Application.ID,
					"name":               cur.Application.Name,
					"status":             cur.Status,
					"published_version":  cur.Application.PublishedVersion,
					"release_id":         cur.ReleaseID,
					"input_schema":       json.RawMessage(publishedSchemaOf(cur)),
					"output_schema":      json.RawMessage(specOr(publishedOutputSchemaOf(cur))),
					"caller_credentials": reqs,
				})
				return res, nil, err
			})
		}
	}
	addInterruptTools(srv, intrs, a)
	return srv
}

// RuntimeAppsHandler serves the workspace-level runtime MCP gateway at
// /mcp/apps. Every published application visible and invokable by the
// key is exposed as its own typed MCP tool with its published input_schema.
func RuntimeAppsHandler(apps Applications, intrs Interrupts) http.Handler {
	h := mcp.NewStreamableHTTPHandler(func(r *http.Request) *mcp.Server {
		p := auth.FromContext(r.Context())
		if p == nil {
			return nil
		}
		return newRuntimeAppsServer(r.Context(), apps, intrs, p.Actor())
	}, &mcp.StreamableHTTPOptions{Stateless: true, MaxRequestBodyBytes: 256 << 10})
	return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		p := auth.FromContext(r.Context())
		switch {
		case p == nil:
			writeErr(w, http.StatusUnauthorized, types.ErrCodeUnauthorized, "API key required")
		case !p.ViaKey():
			writeErr(w, http.StatusForbidden, types.ErrCodeForbidden, "API key required")
		case strings.HasPrefix(p.KeyBoundID, string(store.PrefixApplication)):
			writeErr(w, http.StatusForbidden, types.ErrCodeForbidden, "this key is bound to one application — use /mcp/apps/"+p.KeyBoundID)
		case strings.HasPrefix(p.KeyBoundID, string(store.PrefixInstance)):
			writeErr(w, http.StatusForbidden, types.ErrCodeForbidden, "this key is bound to an instance — use /mcp/dev/instances/"+p.KeyBoundID)
		case p.KeyBoundID != "":
			writeErr(w, http.StatusForbidden, types.ErrCodeForbidden, "this key is bound to a resource — use its scoped endpoint")
		case !workspaceApplicationACL(p.Actor()).invoke:
			writeErr(w, http.StatusForbidden, types.ErrCodeForbidden, "runtime apps MCP requires application invoke permission")
		default:
			h.ServeHTTP(w, r)
		}
	})
}

// RuntimeAppHandler serves the single-application runtime MCP endpoint at
// /mcp/apps/{id}. It exposes the application's published release as a
// typed tool and never exposes draft authoring tools.
func RuntimeAppHandler(apps Applications, ac *access.Checker, appID string, intrs Interrupts) http.Handler {
	h := mcp.NewStreamableHTTPHandler(func(r *http.Request) *mcp.Server {
		p := auth.FromContext(r.Context())
		if p == nil {
			return nil
		}
		return newRuntimeSingleAppServer(r.Context(), apps, intrs, p.Actor(), appID)
	}, &mcp.StreamableHTTPOptions{Stateless: true, MaxRequestBodyBytes: 256 << 10})
	return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		p := auth.FromContext(r.Context())
		switch {
		case p == nil:
			writeErr(w, http.StatusUnauthorized, types.ErrCodeUnauthorized, "API key required")
			return
		case !p.ViaKey():
			writeErr(w, http.StatusForbidden, types.ErrCodeForbidden, "API key required")
			return
		}
		if _, err := ac.Application(r.Context(), p.Actor(), appID, access.Run); err != nil {
			var se *service.Error
			if errors.As(err, &se) && se.Code == types.ErrCodeNotFound {
				writeErr(w, http.StatusNotFound, types.ErrCodeNotFound, "application not found")
				return
			}
			writeErr(w, http.StatusForbidden, types.ErrCodeForbidden, "runtime application MCP requires invoke access to this application")
			return
		}
		h.ServeHTTP(w, r)
	})
}
