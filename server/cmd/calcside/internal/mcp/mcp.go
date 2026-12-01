// Package mcp exposes the sandbox service over the Model Context
// Protocol (streamable HTTP, stateless). It is a thin transport adapter:
// every tool decodes arguments, calls the service with the actor carried
// by the request context, and maps service errors onto isError results.
// Authorization stays in the service layer, so MCP and REST agree.
//
// EP-0022/EP-0023: the MCP surface is deliberately coarser than the
// console's — agents get exec (which requires section metadata and
// runs the section's upstream first), the notebook outline, section
// reads, explicit batch runs, and add_section for authoring without
// execution. Fine-grained save/move/delete authoring stays
// REST/console-only. There is no scratch exec over MCP: every
// execution belongs to a notebook section.
package mcp

import (
	"context"
	"encoding/json"
	"fmt"
	"log/slog"
	"net/http"
	"strings"
	"time"

	"calcside/cmd/calcside/internal/service/catalog"
	runsvc "calcside/cmd/calcside/internal/service/run"

	"github.com/modelcontextprotocol/go-sdk/mcp"

	"calcside/cmd/calcside/internal/auth"
	"calcside/cmd/calcside/internal/service"
	"calcside/cmd/calcside/internal/service/access"
	"calcside/cmd/calcside/internal/service/sandbox"
	"calcside/internal/chart"
	"calcside/internal/runtime"
	"calcside/internal/store"
	"calcside/internal/types"
)

// Sandbox is the slice of the sandbox service the tools call; it is
// satisfied by *sandbox.Service.
type Sandbox interface {
	Create(ctx context.Context, a service.Actor, spec []byte) (*store.Instance, error)
	ExecSection(ctx context.Context, a service.Actor, id, code string, timeout time.Duration, sec *sandbox.SectionInput) (*sandbox.ExecOutcome, error)
	Notebook(ctx context.Context, a service.Actor, id string) (*sandbox.NotebookView, error)
	ReadSection(ctx context.Context, a service.Actor, id, name string, includeOutput bool) (*sandbox.SectionDetail, error)
	AddSection(ctx context.Context, a service.Actor, id, name, description, code, rerun, after string) (*sandbox.SaveSectionResult, error)
	RunSections(ctx context.Context, a service.Actor, id string, sel sandbox.SectionSelector, revision *int64, dryRun bool) (*sandbox.RunReport, error)
	Browse(ctx context.Context, a service.Actor, id, path string, listOnly bool) (*sandbox.FileView, error)
	Delete(ctx context.Context, a service.Actor, id string) error
	Prompt(ctx context.Context, a service.Actor, id, toolPrefix string) (*sandbox.PromptView, error)
}

// Renderer renders one stored chart spec to PNG bytes (EP-0024).
// Implemented by cmd/calcside/internal/render.Client; a nil Renderer
// means the server has no renderer configured and images=true calls
// degrade to text.
type Renderer interface {
	Render(ctx context.Context, spec []byte) ([]byte, error)
}

// Catalog is the read-only extension and capability metadata the MCP
// discovery tool exposes. A nil catalog leaves the tool absent.
type Catalog interface {
	Extensions(ctx context.Context) catalog.ExtensionsView
}

type Interrupts interface {
	ListInterrupts(ctx context.Context, a service.Actor, status string, resumable bool, before string, limit int) ([]*runsvc.InterruptView, string, error)
	GetInterrupt(ctx context.Context, a service.Actor, id string) (*runsvc.InterruptView, error)
	Resume(ctx context.Context, a service.Actor, id string, event json.RawMessage) error
}

type interruptListArgs struct {
	Status    string `json:"status,omitempty"`
	Resumable bool   `json:"resumable,omitempty"`
	Before    string `json:"before,omitempty"`
	Limit     int    `json:"limit,omitempty"`
}

type interruptIDArgs struct {
	ID string `json:"id"`
}

type interruptResumeArgs struct {
	ID    string `json:"id"`
	Event any    `json:"event,omitempty"`
}

func addInterruptTools(srv *mcp.Server, intrs Interrupts, a service.Actor) {
	if intrs == nil {
		return
	}
	mcp.AddTool(srv, &mcp.Tool{Name: "list_interrupts",
		Description: "List the workspace interrupt inbox. resumable=true keeps only interrupts this key may resume; status=pending|resolved|expired filters; before is a cursor."},
		func(ctx context.Context, _ *mcp.CallToolRequest, in interruptListArgs) (*mcp.CallToolResult, any, error) {
			views, next, err := intrs.ListInterrupts(ctx, a, in.Status, in.Resumable, in.Before, in.Limit)
			if err != nil {
				return errText(err), nil, nil
			}
			res, err := jsonText(map[string]any{"interrupts": views, "next": next})
			return res, nil, err
		})
	mcp.AddTool(srv, &mcp.Tool{Name: "get_interrupt",
		Description: "Read one interrupt with its decrypted context and event, resume eligibility and resume URL."},
		func(ctx context.Context, _ *mcp.CallToolRequest, in interruptIDArgs) (*mcp.CallToolResult, any, error) {
			v, err := intrs.GetInterrupt(ctx, a, in.ID)
			if err != nil {
				return errText(err), nil, nil
			}
			res, err := jsonText(v)
			return res, nil, err
		})
	mcp.AddTool(srv, &mcp.Tool{Name: "resume_interrupt",
		Description: "Resume a pending interrupt with a JSON object event. The first resume wins; already_resolved is final. Use list_interrupts/get_interrupt first."},
		func(ctx context.Context, req *mcp.CallToolRequest, in interruptResumeArgs) (*mcp.CallToolResult, any, error) {
			event := json.RawMessage(`{}`)
			if raw, ok := rawToolArg(req, "event"); ok {
				event = raw
			}
			if err := intrs.Resume(ctx, a, in.ID, event); err != nil {
				return errText(err), nil, nil
			}
			return text("resumed"), nil, nil
		})
}

const appSpecGuide = " Application spec: {} means compute only. Top-level keys are ttl_seconds, labels, capabilities, modules, policies, limits, secrets and environment. capabilities may contain fs, net and ext; ext is alias -> {source: \"family@version\", config: {...}} and must come from the extensions tool (use its config fields and dependencies, never guess). modules is alias -> {name, version}; policies is a list (omitted = defaults, [] = none); secrets is name -> {ref: \"VAULT_SECRET\"}; limits holds exec_timeout_ms, max_steps and max_output_bytes. input_schema and output_schema are separate JSON Schema values, not spec keys. create_application accepts spec, input_schema and output_schema; later use update_settings. Never pass an app_ id to instance tools; use application_id with the application tools."

const instructions = "Calcside has two resource kinds. An INSTANCE is an ephemeral, TTL-bound sandbox for exploration: create_instance, exec, run_sections and add_section act on it, and notebook sections are its code units. An APPLICATION is a durable service with a draft and immutable releases: use list_applications and create_application, then edit the draft on this same /mcp connection with application, read_application_section, write_section, delete_section, update_settings, test and check_release. /mcp/applications/{id} remains for an application-bound resource key. Publishing stays human. If a run waits, use list_interrupts/get_interrupt and resume_interrupt. Do not treat an application as a throwaway instance. Sections are modules: give each one responsibility, put shared constants/helpers in named sections, and let main orchestrate; names flow through the dependency graph, not page order. Before adding or configuring an extension, call extensions and use the returned canonical source@version, operation names/parameters, config fields and dependencies; never guess an operation or config shape. Denied or policy_denied results mean the boundary refused the call — do not retry the same action." + appSpecGuide

const readOnlyInstructions = "Calcside read-only MCP access: this key may inspect instance notebooks and files but cannot create instances or run code. An instance is an ephemeral sandbox; an application is a durable service reached at /mcp/applications/{id}. Call notebook for an instance outline, read_section for one section, and list_files / read_file for files. Mutating and execution tools are intentionally absent."

const appWorkspaceInstructions = "Calcside workspace App development: an APPLICATION is a durable service with a draft and immutable releases, not an ephemeral instance. Use list_applications to inspect existing applications and create_application to create a draft. After creation, connect to its /mcp/applications/{id} endpoint to edit and test the draft. Sections are modules: one responsibility each, shared helpers/constants in named sections, and main orchestrates. Before adding an extension, call extensions and use the returned source@version, operations, parameters, config fields and dependencies. Application tools take application_id; never pass an app_ id to instance tools such as notebook, exec or add_section. Application section reads use read_application_section; read_section is instance-only. Publishing, rollback and deletion stay in the console." + appSpecGuide

func errText(err error) *mcp.CallToolResult {
	return &mcp.CallToolResult{IsError: true, Content: []mcp.Content{&mcp.TextContent{Text: err.Error()}}}
}

func text(s string) *mcp.CallToolResult {
	return &mcp.CallToolResult{Content: []mcp.Content{&mcp.TextContent{Text: s}}}
}

func jsonText(v any) (*mcp.CallToolResult, error) {
	b, err := json.Marshal(v)
	if err != nil {
		return nil, err
	}
	return text(string(b)), nil
}

type createArgs struct {
	Labels     map[string]string `json:"labels,omitempty"`
	TTLSeconds *int64            `json:"ttl_seconds,omitempty"`
}

type createOut struct {
	InstanceID string `json:"instance_id"`
	ExpiresAt  string `json:"expires_at"`
	Prompt     string `json:"prompt"`
}

type execSectionArgs struct {
	Name        string `json:"name"`
	Description string `json:"description,omitempty"`
	Rerun       string `json:"rerun,omitempty"`
	After       string `json:"after,omitempty"`
	Revision    *int64 `json:"revision,omitempty"`
}

type execArgs struct {
	InstanceID string           `json:"instance_id"`
	Code       string           `json:"code"`
	Section    *execSectionArgs `json:"section,omitempty"`
	Images     bool             `json:"images,omitempty"`
}

type instanceOnlyArgs struct {
	InstanceID string `json:"instance_id"`
}

type readSectionArgs struct {
	InstanceID    string `json:"instance_id"`
	Name          string `json:"name"`
	IncludeOutput bool   `json:"include_output,omitempty"`
	Images        bool   `json:"images,omitempty"`
}

type addSectionArgs struct {
	InstanceID   string `json:"instance_id"`
	Name         string `json:"name"`
	Description  string `json:"description,omitempty"`
	Code         string `json:"code"`
	Rerun        string `json:"rerun,omitempty"`
	AfterSection string `json:"after_section,omitempty"`
}

type runArgs struct {
	InstanceID string `json:"instance_id"`
	// Sections is "all", "stale", one name, or a list of names — kept
	// as any so the tool schema accepts every form.
	Sections any    `json:"sections"`
	Revision *int64 `json:"revision,omitempty"`
	DryRun   bool   `json:"dry_run,omitempty"`
	Images   bool   `json:"images,omitempty"`
}

type pathArgs struct {
	InstanceID string `json:"instance_id"`
	Path       string `json:"path,omitempty"`
}

type deleteArgs struct {
	InstanceID string `json:"instance_id"`
}

// effID resolves the target instance: bound servers pin calls to their
// instance when the argument is empty.
func effID(arg, bound string) string {
	if arg == "" {
		return bound
	}
	return arg
}

// displayLine formats one display's summary line; suffix carries the
// image marker appended by an images=true request ("" otherwise).
func displayLine(d runtime.Display, suffix string) string {
	if d.Title != "" {
		return fmt.Sprintf("displayed: %q (%s)%s", d.Title, chart.Summary(d.Spec), suffix)
	}
	return fmt.Sprintf("displayed: (%s)%s", chart.Summary(d.Spec), suffix)
}

// displaySuffix returns suffixes[i] when present.
func displaySuffix(suffixes []string, i int) string {
	if i < len(suffixes) {
		return suffixes[i]
	}
	return ""
}

// displayImages renders each display's stored spec for an images=true
// request. It returns one suffix per display — appended to the
// displayed:/display_summaries line — plus the PNG contents to attach
// after the text block. Rendering problems degrade to a text suffix:
// they never set IsError and never fail the tool call.
func displayImages(ctx context.Context, r Renderer, displays []runtime.Display) ([]string, []mcp.Content) {
	suffixes := make([]string, len(displays))
	if len(displays) == 0 {
		return suffixes, nil
	}
	if r == nil {
		for i := range suffixes {
			suffixes[i] = " [image unavailable: no renderer configured]"
		}
		return suffixes, nil
	}
	images := make([]mcp.Content, 0, len(displays))
	n := 0
	for i, d := range displays {
		png, err := r.Render(ctx, d.Spec)
		if err != nil {
			slog.Warn("mcp: chart render failed", "err", err)
			suffixes[i] = " [image unavailable: render failed]"
			continue
		}
		n++
		suffixes[i] = fmt.Sprintf(" [image %d]", n)
		images = append(images, &mcp.ImageContent{MIMEType: "image/png", Data: png})
	}
	return suffixes, images
}

// execOutcomeText formats an exec result like the pre-notebook tool did,
// plus a compact notebook trailer when the call was sectioned or drift
// changed. imgSuffixes is parallel to res.Displays (nil/empty leaves
// the output byte-for-byte identical to the text-only form).
func execOutcomeText(out *sandbox.ExecOutcome, imgSuffixes []string) string {
	res := out.View
	var b strings.Builder
	if res.Error != nil {
		if res.Output != "" {
			b.WriteString(res.Output)
			b.WriteString("\n")
		}
		b.WriteString("error[" + string(res.Error.Type) + "]: " + res.Error.Message)
		if res.Error.Backtrace != "" {
			b.WriteString("\n" + res.Error.Backtrace)
		}
	} else {
		b.WriteString(res.Output)
	}
	for i, d := range res.Displays {
		b.WriteString("\n" + displayLine(d, displaySuffix(imgSuffixes, i)))
	}
	if out.Section != "" {
		fmt.Fprintf(&b, "\n[section %s → %s · notebook_rev %d]", out.Section, out.State, out.Revision)
	} else if out.Drift > 0 {
		fmt.Fprintf(&b, "\n[drift %d · notebook_rev %d]", out.Drift, out.Revision)
	}
	if len(out.Upstream) > 0 {
		parts := make([]string, 0, len(out.Upstream))
		for _, u := range out.Upstream {
			s := u.Name + ":" + u.Status
			if u.Reason != "" {
				s += " (" + u.Reason + ")"
			}
			parts = append(parts, s)
		}
		b.WriteString("\nupstream: " + strings.Join(parts, ", "))
	}
	return b.String()
}

// sectionDetailWire strips chart spec payloads from a section read: MCP
// callers keep kind/title/redacted plus one summary line per display
// instead of the full spec JSON (EP-0024). imgSuffixes is parallel to
// d.Displays and appends the image marker to each summary entry.
func sectionDetailWire(d *sandbox.SectionDetail, imgSuffixes []string) any {
	raw, err := json.Marshal(d)
	if err != nil || len(d.Displays) == 0 {
		return d
	}
	var m map[string]any
	if json.Unmarshal(raw, &m) != nil {
		return d
	}
	if ds, ok := m["displays"].([]any); ok {
		sums := make([]string, 0, len(d.Displays))
		for i, item := range ds {
			if dm, ok := item.(map[string]any); ok {
				delete(dm, "spec")
				if i < len(d.Displays) {
					sums = append(sums, chart.Summary(d.Displays[i].Spec)+displaySuffix(imgSuffixes, i))
				}
			}
		}
		m["display_summaries"] = sums
	}
	return m
}

// addExtensionTool exposes the extension catalog and its operations to an
// agent so it can configure a spec without out-of-band documentation.
func addExtensionTool(srv *mcp.Server, cat Catalog) {
	if cat == nil {
		return
	}
	mcp.AddTool(srv, &mcp.Tool{Name: "extensions",
		Description: "Call this before adding or configuring an extension. Returns canonical sources, versions, descriptions, dependencies, operations, operation parameters and config fields. Read-only; secret values are never returned."},
		func(ctx context.Context, _ *mcp.CallToolRequest, _ struct{}) (*mcp.CallToolResult, any, error) {
			res, err := jsonText(cat.Extensions(ctx))
			return res, nil, err
		})
}

// newServer builds one stateless workspace server for the actor resolved
// from the request. The tool surface follows the actor's authority:
// full access gets every tool, restricted keys keep the service-enforced
// spec scope, and view-only keys get read-only tools.
func newServer(sb Sandbox, apps Applications, intrs Interrupts, cat Catalog, a service.Actor, r Renderer) *mcp.Server {
	srv := newServerMode(sb, a, "", nil, "", cat, r)
	addWorkspaceApplicationTools(srv, apps, a)
	addInterruptTools(srv, intrs, a)
	return srv
}

// newServerMode builds one stateless server; when bound is non-empty
// the server is pinned to that instance: no create/delete tools and
// instance_id arguments default to the bound instance.
func newServerMode(sb Sandbox, a service.Actor, bound string, boundIn *store.Instance, prompt string, cat Catalog, ren Renderer) *mcp.Server {
	instView, instRun, instCreate, instDelete := true, !a.KeyViewOnly, !a.KeyViewOnly, !a.KeyViewOnly
	if a.HasWorkspaceACL() {
		instView = a.KeyACL.Instances.View
		instRun = a.KeyACL.Instances.Run
		instCreate = a.KeyACL.Instances.Create
		instDelete = a.KeyACL.Instances.Delete
	}
	readOnly := bound == "" && instView && !instRun && !instCreate && !instDelete
	appPerms := workspaceApplicationACL(a)
	inst := instructions
	if bound == "" && !instView && (appPerms.view || appPerms.create) {
		inst = appWorkspaceInstructions
	} else if readOnly {
		inst = readOnlyInstructions
	}
	if prompt != "" {
		inst = prompt
	}
	srv := mcp.NewServer(&mcp.Implementation{Name: "calcside"}, &mcp.ServerOptions{Instructions: inst})
	addExtensionTool(srv, cat)
	if bound == "" && instCreate {
		mcp.AddTool(srv, &mcp.Tool{Name: "create_instance",
			Description: "Create an ephemeral sandbox instance (not a durable application) from this key's instance spec. Returns instance_id, expires_at and the agent prompt."},
			func(ctx context.Context, _ *mcp.CallToolRequest, in createArgs) (*mcp.CallToolResult, any, error) {
				body, _ := json.Marshal(in)
				inst, err := sb.Create(ctx, a, body)
				if err != nil {
					return errText(err), nil, nil
				}
				pv, err := sb.Prompt(ctx, a, inst.ID, "")
				if err != nil {
					return errText(err), nil, nil
				}
				res, err := jsonText(createOut{InstanceID: inst.ID, ExpiresAt: inst.ExpiresAt.Format(time.RFC3339), Prompt: pv.Prompt})
				return res, nil, err
			})
	}
	if instRun {
		mcp.AddTool(srv, &mcp.Tool{Name: "exec",
			Description: "Run Starlark code on an instance AS a notebook section — section {name, description?, rerun?, after?} is required: the section is saved BEFORE running (failed code is preserved as a failed section) and every upstream section that is not fresh runs first, in dependency order. There is no scratch exec over MCP. Set images=true to also get a PNG snapshot of each chart the run displays (requires a server-side renderer; otherwise the summary says the image is unavailable)."},
			func(ctx context.Context, _ *mcp.CallToolRequest, in execArgs) (*mcp.CallToolResult, any, error) {
				if in.Section == nil {
					return errText(service.BadRequest("exec requires section={name, description}: every execution belongs to a notebook section so its inputs and outputs stay visible. For a throwaway probe reuse one section, e.g. name \"probe\".")), nil, nil
				}
				sec := &sandbox.SectionInput{
					Name: in.Section.Name, Description: in.Section.Description,
					Rerun: in.Section.Rerun, After: in.Section.After, Revision: in.Section.Revision,
				}
				out, err := sb.ExecSection(ctx, a, effID(in.InstanceID, bound), in.Code, 0, sec)
				if err != nil {
					return errText(err), nil, nil
				}
				var suffixes []string
				var images []mcp.Content
				if in.Images {
					suffixes, images = displayImages(ctx, ren, out.View.Displays)
				}
				t := execOutcomeText(out, suffixes)
				content := append([]mcp.Content{&mcp.TextContent{Text: t}}, images...)
				if out.View.Error != nil {
					return &mcp.CallToolResult{IsError: true, Content: content}, nil, nil
				}
				return &mcp.CallToolResult{Content: content}, nil, nil
			})
	}
	if instView {
		mcp.AddTool(srv, &mcp.Tool{Name: "notebook",
			Description: "Read the instance's notebook outline: every section's state (not_run/fresh/stale/failed), defines and reads (name ← provider), effects, blocked diagnostics, plus guidance. Read-only — never restores a lost instance."},
			func(ctx context.Context, _ *mcp.CallToolRequest, in instanceOnlyArgs) (*mcp.CallToolResult, any, error) {
				v, err := sb.Notebook(ctx, a, effID(in.InstanceID, bound))
				if err != nil {
					return errText(err), nil, nil
				}
				var b strings.Builder
				b.WriteString(v.Outline)
				fmt.Fprintf(&b, "\n\nrevision %d · drift %d · status %s · incarnation %d", v.Revision, v.Drift, v.Status, v.Incarnation)
				if v.RestoredAt != nil {
					fmt.Fprintf(&b, " · restored %s — memory/files emptied at restore", v.RestoredAt.UTC().Format(time.RFC3339))
					if v.RestoredEmpty {
						b.WriteString("; still empty, nothing has run this incarnation")
					}
				}
				if len(v.Next) > 0 {
					b.WriteString("\nnext:")
					for _, n := range v.Next {
						b.WriteString("\n- " + n)
					}
				}
				return text(b.String()), nil, nil
			})
		mcp.AddTool(srv, &mcp.Tool{Name: "read_section",
			Description: "Read one notebook section: metadata plus its code; include_output adds the last run's output/error. Set images=true to also get a PNG snapshot of each chart in the last run's output (implies include_output; requires a server-side renderer)."},
			func(ctx context.Context, _ *mcp.CallToolRequest, in readSectionArgs) (*mcp.CallToolResult, any, error) {
				// Displays only come with output, so images implies it.
				includeOutput := in.IncludeOutput || in.Images
				d, err := sb.ReadSection(ctx, a, effID(in.InstanceID, bound), in.Name, includeOutput)
				if err != nil {
					return errText(err), nil, nil
				}
				var suffixes []string
				var images []mcp.Content
				if in.Images {
					suffixes, images = displayImages(ctx, ren, d.Displays)
				}
				res, err := jsonText(sectionDetailWire(d, suffixes))
				if err != nil {
					return res, nil, err
				}
				// Image blocks follow the JSON text block.
				res.Content = append(res.Content, images...)
				return res, nil, nil
			})
	}
	// runSections is the canonical batch-run tool — the only run
	// surface agents get (no alias, no fine-grained authoring tools).
	// The agent prompt names run_sections so every surface agrees.
	runSections := func(ctx context.Context, _ *mcp.CallToolRequest, in runArgs) (*mcp.CallToolResult, any, error) {
		raw, _ := json.Marshal(in.Sections)
		sel, err := parseSections(raw)
		if err != nil {
			return errText(err), nil, nil
		}
		rep, err := sb.RunSections(ctx, a, effID(in.InstanceID, bound), sel, in.Revision, in.DryRun)
		if err != nil {
			return errText(err), nil, nil
		}
		var b strings.Builder
		for _, r := range rep.Results {
			fmt.Fprintf(&b, "%s: %s", r.Name, r.Status)
			if r.Reason != "" {
				b.WriteString(" (" + r.Reason + ")")
			} else if r.SkippedReason != "" {
				b.WriteString(" (" + r.SkippedReason + ")")
			}
			if r.Error != "" {
				b.WriteString(" — " + firstLine(r.Error))
			}
			b.WriteString("\n")
		}
		fmt.Fprintf(&b, "\nrevision %d · drift %d · incarnation %d", rep.Revision, rep.Drift, rep.Incarnation)
		for _, w := range rep.Warnings {
			b.WriteString("\nwarning: " + w)
		}
		var images []mcp.Content
		if in.Images {
			if name, ok := sectionImageTarget(sel, rep, in.DryRun); ok {
				if d, err := sb.ReadSection(ctx, a, effID(in.InstanceID, bound), name, true); err == nil && len(d.Displays) > 0 {
					suffixes, imgs := displayImages(ctx, ren, d.Displays)
					for i, disp := range d.Displays {
						b.WriteString("\n" + displayLine(disp, displaySuffix(suffixes, i)))
					}
					images = imgs
				}
			} else if sel.All || sel.Stale || len(sel.Names) != 1 {
				b.WriteString("\nimages: pass a single section name to get images")
			}
		}
		failed := rep.Restored
		for _, r := range rep.Results {
			if r.Status == "error" {
				failed = true
			}
		}
		content := append([]mcp.Content{&mcp.TextContent{Text: b.String()}}, images...)
		if failed {
			return &mcp.CallToolResult{IsError: true, Content: content}, nil, nil
		}
		return &mcp.CallToolResult{Content: content}, nil, nil
	}
	runDesc := "Run notebook sections in dependency order: sections is \"all\", \"stale\", one name, or a list of names. A run first executes every upstream section that is not fresh; bulk selections skip once-sections that already succeeded unless needed upstream; execution stops at the first failure and reports the rest not_run. Set dry_run to preview planned/reused/skipped without executing. Set images=true with a single section name to also get a PNG snapshot of that section's charts (requires a server-side renderer). On a lost instance the first run restores an EMPTY process and returns instance_restored without executing — call it again afterwards."
	if instRun {
		mcp.AddTool(srv, &mcp.Tool{Name: "run_sections", Description: runDesc}, runSections)
		mcp.AddTool(srv, &mcp.Tool{Name: "add_section",
			Description: "Create a NEW notebook section WITHOUT running it — fails if the name already exists (edit via exec with section metadata instead). Args: name ([a-z][a-z0-9_]{0,47}), description (required, one line), code (may be empty), optional rerun (safe|once) and after_section to insert after a named section. The current notebook revision is fetched server-side."},
			func(ctx context.Context, _ *mcp.CallToolRequest, in addSectionArgs) (*mcp.CallToolResult, any, error) {
				res, err := sb.AddSection(ctx, a, effID(in.InstanceID, bound), in.Name, in.Description, in.Code, in.Rerun, in.AfterSection)
				if err != nil {
					return errText(err), nil, nil
				}
				return text(fmt.Sprintf("saved section %s at position %d (notebook_rev %d, state %s)",
					res.Section.Name, res.Section.Position, res.Revision, sectionStateOf(res.Section))), nil, nil
			})
	}
	specJSON := a.KeySpec
	if bound != "" && boundIn != nil {
		specJSON = boundIn.Spec
	}
	var spec struct {
		Capabilities map[string]json.RawMessage `json:"capabilities"`
	}
	hasFS := false
	if len(specJSON) > 0 {
		if err := json.Unmarshal(specJSON, &spec); err == nil {
			_, hasFS = spec.Capabilities["fs"]
		}
	}
	// Workspace-scoped full and view-only keys have no instance spec;
	// they can browse every instance they can already see over REST.
	if instView && (hasFS || (bound == "" && len(a.KeySpec) == 0)) {
		mcp.AddTool(srv, &mcp.Tool{Name: "list_files",
			Description: "List a directory in the instance filesystem."},
			func(ctx context.Context, _ *mcp.CallToolRequest, in pathArgs) (*mcp.CallToolResult, any, error) {
				v, err := sb.Browse(ctx, a, effID(in.InstanceID, bound), in.Path, true)
				if err != nil {
					return errText(err), nil, nil
				}
				res, err := jsonText(v)
				return res, nil, err
			})
		mcp.AddTool(srv, &mcp.Tool{Name: "read_file",
			Description: "Read a file's content from the instance filesystem (secrets redacted)."},
			func(ctx context.Context, _ *mcp.CallToolRequest, in pathArgs) (*mcp.CallToolResult, any, error) {
				v, err := sb.Browse(ctx, a, effID(in.InstanceID, bound), in.Path, false)
				if err != nil {
					return errText(err), nil, nil
				}
				res, err := jsonText(v)
				return res, nil, err
			})
	}
	if bound == "" && instDelete {
		mcp.AddTool(srv, &mcp.Tool{Name: "delete_instance",
			Description: "Delete an instance created by this key."},
			func(ctx context.Context, _ *mcp.CallToolRequest, in deleteArgs) (*mcp.CallToolResult, any, error) {
				if err := sb.Delete(ctx, a, effID(in.InstanceID, bound)); err != nil {
					return errText(err), nil, nil
				}
				return text("deleted"), nil, nil
			})
	}
	return srv
}

// sectionImageTarget reports whether a run_sections images=true request
// can attach renders: the selection must be exactly one section name,
// not a dry run, and that section's result must have produced output
// (ok, error, or reused — the last two still carry last-run displays).
func sectionImageTarget(sel sandbox.SectionSelector, rep *sandbox.RunReport, dryRun bool) (string, bool) {
	if dryRun || sel.All || sel.Stale || len(sel.Names) != 1 {
		return "", false
	}
	name := sel.Names[0]
	for _, r := range rep.Results {
		if r.Name == name {
			switch r.Status {
			case "ok", "error", "reused":
				return name, true
			}
			return "", false
		}
	}
	return "", false
}

// parseSections normalizes the run tool's sections argument: "all",
// "stale", a single name, or a list of names.
func parseSections(raw json.RawMessage) (sandbox.SectionSelector, error) {
	var names []string
	if err := json.Unmarshal(raw, &names); err == nil {
		return sandbox.SectionSelector{Names: names}, nil
	}
	var s string
	if err := json.Unmarshal(raw, &s); err != nil {
		return sandbox.SectionSelector{}, service.BadRequest("sections must be \"all\", \"stale\", a name, or a list of names")
	}
	switch s {
	case "all":
		return sandbox.SectionSelector{All: true}, nil
	case "stale":
		return sandbox.SectionSelector{Stale: true}, nil
	default:
		return sandbox.SectionSelector{Names: []string{s}}, nil
	}
}

// sectionStateOf approximates the saved section's state for the
// add_section receipt: a brand-new section is not_run; a re-saved one
// that previously ran is stale (its stored run facts decide).
func sectionStateOf(sec *store.NotebookSection) string {
	if sec.LastRunSeq == 0 || sec.LastIncarnation == 0 {
		return sandbox.SectionNotRun
	}
	if sec.CodeSHA256 != sec.LastCodeSHA256 {
		return sandbox.SectionStale
	}
	return sandbox.SectionFresh
}

func firstLine(s string) string {
	if i := strings.IndexByte(s, '\n'); i >= 0 {
		return s[:i]
	}
	return s
}

// Handler returns the /mcp handler. Every workspace-scoped API key may
// use it; the tool surface follows the key's authority. Keys bound to an
// instance or application use their scoped URL instead. r is the optional
// chart renderer for images=true tool arguments.
func Handler(sb Sandbox, apps Applications, intrs Interrupts, cat Catalog, ren Renderer) http.Handler {
	h := mcp.NewStreamableHTTPHandler(func(r *http.Request) *mcp.Server {
		p := auth.FromContext(r.Context())
		if p == nil {
			return nil
		}
		return newServer(sb, apps, intrs, cat, p.Actor(), ren)
	}, &mcp.StreamableHTTPOptions{Stateless: true, MaxRequestBodyBytes: sandbox.MaxCodeBytes + 64<<10})
	return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		p := auth.FromContext(r.Context())
		switch {
		case p == nil:
			writeErr(w, http.StatusUnauthorized, types.ErrCodeUnauthorized, "API key required")
		case !p.ViaKey():
			writeErr(w, http.StatusForbidden, types.ErrCodeForbidden, "API key required")
		case strings.HasPrefix(p.KeyBoundID, string(store.PrefixInstance)):
			writeErr(w, http.StatusForbidden, types.ErrCodeForbidden, "this key is bound to an instance — use the instance URL")
		case strings.HasPrefix(p.KeyBoundID, string(store.PrefixApplication)):
			writeErr(w, http.StatusForbidden, types.ErrCodeForbidden, "this key is bound to an application — use the application URL")
		case p.KeyBoundID != "":
			writeErr(w, http.StatusForbidden, types.ErrCodeForbidden, "this key is bound to a resource — use its scoped endpoint")
		default:
			h.ServeHTTP(w, r)
		}
	})
}

// InstanceHandler pins the session to one instance; any key with Run
// on it (bound, restricted, full) may use it. ren is the optional chart
// renderer for images=true tool arguments.
func InstanceHandler(sb Sandbox, ac *access.Checker, instanceID string, cat Catalog, ren Renderer) http.Handler {
	h := mcp.NewStreamableHTTPHandler(func(r *http.Request) *mcp.Server {
		p := auth.FromContext(r.Context())
		if p == nil {
			return nil
		}
		a := p.Actor()
		in, err := ac.Instance(r.Context(), a, instanceID, access.Run)
		if err != nil {
			return nil
		}
		pv, _ := sb.Prompt(r.Context(), a, instanceID, "")
		prompt := ""
		if pv != nil {
			prompt = pv.Prompt
		}
		return newServerMode(sb, a, instanceID, in, prompt, cat, ren)
	}, &mcp.StreamableHTTPOptions{Stateless: true, MaxRequestBodyBytes: sandbox.MaxCodeBytes + 64<<10})
	return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		p := auth.FromContext(r.Context())
		switch {
		case p == nil:
			writeErr(w, http.StatusUnauthorized, types.ErrCodeUnauthorized, "API key required")
		case !p.ViaKey():
			writeErr(w, http.StatusForbidden, types.ErrCodeForbidden, "API key required")
		case p.KeyViewOnly:
			writeErr(w, http.StatusForbidden, types.ErrCodeForbidden, "view-only keys cannot use MCP")
		default:
			h.ServeHTTP(w, r)
		}
	})
}

func writeErr(w http.ResponseWriter, code int, ecode types.APIErrorCode, msg string) {
	w.Header().Set("Content-Type", "application/json")
	w.WriteHeader(code)
	_ = json.NewEncoder(w).Encode(map[string]any{"error": map[string]any{"code": string(ecode), "message": msg}})
}
