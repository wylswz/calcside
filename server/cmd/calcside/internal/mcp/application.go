package mcp

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"net/http"
	"slices"
	"strings"

	"github.com/modelcontextprotocol/go-sdk/mcp"

	"calcside/cmd/calcside/internal/auth"
	"calcside/cmd/calcside/internal/service"
	"calcside/cmd/calcside/internal/service/access"
	"calcside/cmd/calcside/internal/service/application"
	"calcside/internal/notebook"
	"calcside/internal/runtime"
	"calcside/internal/store"
	"calcside/internal/types"
)

// Applications is the slice of the application service the application
// development tools call; it is satisfied by *application.Service.
// Every tool works on the real draft: there is no copy to promote.
// Publish, rollback and delete are deliberately absent — a develop key
// edits and tests, the human ships from the console.
type Applications interface {
	Get(ctx context.Context, a service.Actor, id string) (*application.View, error)
	Update(ctx context.Context, a service.Actor, id string, r application.UpdateRequest) (*application.View, error)
	Test(ctx context.Context, a service.Actor, id string, version int64, input json.RawMessage, entry string) (*application.RunView, error)
	Invoke(ctx context.Context, a service.Actor, id string, input json.RawMessage) (*application.RunView, error)
	ListTestCases(ctx context.Context, a service.Actor, appID string) ([]*store.ApplicationTestCase, *store.ApplicationTestSuiteRun, error)
	CreateTestCase(ctx context.Context, a service.Actor, appID string, req application.TestCaseInput) (*store.ApplicationTestCase, error)
	UpdateTestCase(ctx context.Context, a service.Actor, appID, caseID string, req application.TestCaseInput) (*store.ApplicationTestCase, error)
	DeleteTestCase(ctx context.Context, a service.Actor, appID, caseID string) error
	RunTestCases(ctx context.Context, a service.Actor, appID string, version int64, caseIDs []string) (*store.ApplicationTestSuiteRun, error)
	CheckRelease(ctx context.Context, a service.Actor, id string, draftVersion int64) (*application.ReleaseCheckResult, error)
	Create(ctx context.Context, a service.Actor, r application.CreateRequest) (*application.View, error)
	List(ctx context.Context, a service.Actor, after string, limit int) ([]*application.View, error)
}

const appInstructions = "Calcside application development: this is a DURABLE APPLICATION draft, not an ephemeral instance. The application is a Starlark notebook with a draft and immutable releases; section main defines main(input) and returns a JSON object. Treat sections as modules: one responsibility per section, shared constants/helpers in named sections, and main orchestrates; sections share top-level names through the dependency graph and page order is not execution order. Call application first for the outline. Edit with write_section / delete_section / update_settings, run the draft with test (entry is a debug call), keep regression cases with save_test_case + run_test_cases, and finish with check_release. Before adding or configuring an extension, call extensions and use the returned canonical source@version, operations, parameters, config fields and dependencies; never guess. Every write is version-checked; pass the version you last read. help(name) inside code documents stdlib modules and capability ops. Publishing is a human action — there is no publish tool. Denied or policy_denied results mean the boundary refused the call — do not retry the same action." + appSpecGuide

const appInvokeInstructions = "Calcside application invoke: this server is pinned to ONE published application. Call application for its contract and published status, then invoke with the JSON input object to call the live release. Draft editing, publishing, rollback and deletion are not available to this key."

type appVersionArgs struct {
	Version int64 `json:"version,omitempty"`
}

type appSectionArgs struct {
	Name string `json:"name"`
}

type writeSectionArgs struct {
	Name    string `json:"name"`
	Code    string `json:"code"`
	After   string `json:"after,omitempty"`
	Version int64  `json:"version,omitempty"`
}

type deleteSectionArgs struct {
	Name    string `json:"name"`
	Version int64  `json:"version,omitempty"`
}

type updateSettingsArgs struct {
	Name              string `json:"name,omitempty"`
	Spec              any    `json:"spec,omitempty"`
	InputSchema       any    `json:"input_schema,omitempty"`
	OutputSchema      any    `json:"output_schema,omitempty"`
	ClearInputSchema  bool   `json:"clear_input_schema,omitempty"`
	ClearOutputSchema bool   `json:"clear_output_schema,omitempty"`
	Version           int64  `json:"version,omitempty"`
}

type appTestArgs struct {
	Input any    `json:"input,omitempty"`
	Entry string `json:"entry,omitempty"`
}

type appInvokeArgs struct {
	Input any `json:"input,omitempty"`
}

type appCreateArgs struct {
	Name         string `json:"name,omitempty"`
	Spec         any    `json:"spec,omitempty"`
	InputSchema  any    `json:"input_schema,omitempty"`
	OutputSchema any    `json:"output_schema,omitempty"`
}

type appSummary struct {
	ID      string `json:"id"`
	Name    string `json:"name"`
	Status  string `json:"status"`
	Version int64  `json:"version"`
	MCPPath string `json:"mcp_path"`
}

func workspaceApplicationACL(a service.Actor) workspaceAppPerms {
	if a.HasWorkspaceACL() {
		return workspaceAppPerms{
			view: a.KeyACL.Applications.View, invoke: a.KeyACL.Applications.Invoke,
			create: a.KeyACL.Applications.Create, edit: a.KeyACL.Applications.Edit,
		}
	}
	if a.ViaKey() && a.KeyBoundID == "" && !a.Restricted() {
		return workspaceAppPerms{view: true, invoke: !a.KeyViewOnly, create: !a.KeyViewOnly, edit: !a.KeyViewOnly}
	}
	return workspaceAppPerms{}
}

func addWorkspaceApplicationTools(srv *mcp.Server, apps Applications, a service.Actor) {
	if apps == nil {
		return
	}
	p := workspaceApplicationACL(a)
	if !p.view && !p.create {
		return
	}
	if p.view {
		mcp.AddTool(srv, &mcp.Tool{Name: "list_applications",
			Description: "List applications in this workspace with their status, draft version and application MCP path. Read-only."},
			func(ctx context.Context, _ *mcp.CallToolRequest, _ struct{}) (*mcp.CallToolResult, any, error) {
				rows, err := apps.List(ctx, a, "", 200)
				if err != nil {
					return errText(err), nil, nil
				}
				out := make([]appSummary, 0, len(rows))
				for _, v := range rows {
					out = append(out, appSummary{
						ID: v.Application.ID, Name: v.Application.Name, Status: v.Status,
						Version: v.Application.Version, MCPPath: "/mcp/applications/" + v.Application.ID,
					})
				}
				res, err := jsonText(out)
				return res, nil, err
			})
	}
	if p.create {
		mcp.AddTool(srv, &mcp.Tool{Name: "create_application",
			Description: "Create a durable application draft (not an ephemeral instance) in this workspace. Optional spec, input_schema and output_schema follow the instruction guide; call extensions before configuring an extension. Returns the application id, draft version and its /mcp/applications/{id} path."},
			func(ctx context.Context, req *mcp.CallToolRequest, in appCreateArgs) (*mcp.CallToolResult, any, error) {
				cr := application.CreateRequest{Name: in.Name}
				if raw, ok := rawToolArg(req, "spec"); ok {
					cr.Spec = raw
				}
				if raw, ok := rawToolArg(req, "input_schema"); ok {
					cr.InputSchema = raw
				}
				if raw, ok := rawToolArg(req, "output_schema"); ok {
					cr.OutputSchema = raw
				}
				v, err := apps.Create(ctx, a, cr)
				if err != nil {
					return errText(err), nil, nil
				}
				res, err := jsonText(appSummary{
					ID: v.Application.ID, Name: v.Application.Name, Status: v.Status,
					Version: v.Application.Version, MCPPath: "/mcp/applications/" + v.Application.ID,
				})
				return res, nil, err
			})
	}
	addWorkspaceApplicationDevTools(srv, apps, a, p)
}

type saveTestCaseArgs struct {
	ID                string           `json:"id,omitempty"`
	Name              string           `json:"name"`
	Description       string           `json:"description,omitempty"`
	Input             any              `json:"input,omitempty"`
	Interrupts        []map[string]any `json:"interrupts,omitempty"`
	ExpectStatus      string           `json:"expect_status,omitempty"`
	ExpectedOutput    any              `json:"expected_output,omitempty"`
	OutputMatchMode   string           `json:"output_match_mode,omitempty"`
	ExpectedErrorCode string           `json:"expected_error_code,omitempty"`
}

type testCaseIDArgs struct {
	ID string `json:"id"`
}

type runTestCasesArgs struct {
	IDs []string `json:"ids,omitempty"`
}

// draftVersion resolves the version a write is checked against: the
// caller's when given (stale → conflict), else the one just read.
func draftVersion(arg int64, app *store.Application) (int64, error) {
	if arg != 0 && arg != app.Version {
		return 0, service.Errf(types.ErrCodeConflict, "application changed: draft is at version %d, you passed %d — re-read with application", app.Version, arg)
	}
	return app.Version, nil
}

func updateFrom(app *store.Application, version int64) application.UpdateRequest {
	return application.UpdateRequest{
		Version: version, Name: app.Name, Sections: slices.Clone(app.Sections),
		Spec: app.Spec, InputSchema: app.InputSchema, OutputSchema: app.OutputSchema,
	}
}

// rawToolArg extracts one free-form argument from the original request.
// Decoding through any would round large integers through float64 and would
// erase the difference between an omitted field and an explicit null.
func rawToolArg(req *mcp.CallToolRequest, name string) (json.RawMessage, bool) {
	if req == nil || req.Params == nil || len(req.Params.Arguments) == 0 {
		return nil, false
	}
	var fields map[string]json.RawMessage
	if err := json.Unmarshal(req.Params.Arguments, &fields); err != nil {
		return nil, false
	}
	raw, ok := fields[name]
	return raw, ok
}

// schemaArg maps an update_settings schema argument: clear resets it to
// the default open object, absent keeps the current schema.
func schemaArg(raw json.RawMessage, present, clear bool, cur json.RawMessage) json.RawMessage {
	switch {
	case clear:
		return nil
	case !present:
		return cur
	}
	return raw
}

// appOutline renders the draft for an agent: header, contract, spec,
// every section with its static facts, and graph diagnostics.
func appOutline(v *application.View) string {
	app := v.Application
	var b strings.Builder
	fmt.Fprintf(&b, "application %q (%s) · draft version %d · published version %d · status %s", app.Name, app.ID, app.Version, app.PublishedVersion, v.Status)
	if v.HasUnpublishedChanges {
		b.WriteString(" · unpublished changes")
	}
	schema := func(raw json.RawMessage) string {
		if len(raw) == 0 {
			return "open object (default)"
		}
		return string(raw)
	}
	fmt.Fprintf(&b, "\ninput_schema: %s\noutput_schema: %s\nspec: %s", schema(app.InputSchema), schema(app.OutputSchema), string(specOr(app.Spec)))

	g, entries := application.DraftNotebook(app)
	caps := draftCaps(app.Spec)
	b.WriteString("\n\nsections (notebook order):")
	for _, sec := range app.Sections {
		gs, _, _ := notebook.ApplicationSourceFacts(sec.ID, sec.Code, caps)
		fmt.Fprintf(&b, "\n- %s (%d lines)", sec.ID, strings.Count(sec.Code, "\n")+1)
		if !gs.ParseOK {
			b.WriteString(" · parse error")
		}
		if e := entries[sec.ID]; len(e) > 0 {
			b.WriteString(" · entries: " + strings.Join(e, ", "))
		}
		if len(gs.Defines) > 0 {
			b.WriteString(" · defines: " + strings.Join(gs.Defines, ", "))
		}
		var reads []string
		for _, e := range g.Edges {
			if e.To == sec.ID {
				reads = append(reads, e.Name+" ← "+e.From)
			}
		}
		if len(reads) > 0 {
			b.WriteString(" · reads: " + strings.Join(reads, ", "))
		}
	}
	if len(g.Diagnostics) > 0 {
		b.WriteString("\n\ndiagnostics:")
		for _, d := range g.Diagnostics {
			fmt.Fprintf(&b, "\n- %s: %s", d.Kind, d.Message)
		}
	}
	return b.String()
}

func specOr(raw json.RawMessage) json.RawMessage {
	if len(raw) == 0 {
		return json.RawMessage(`{}`)
	}
	return raw
}

func draftCaps(spec json.RawMessage) []string {
	caps := []string{"io"}
	var s runtime.Spec
	if json.Unmarshal(spec, &s) == nil {
		for n := range s.Capabilities {
			caps = append(caps, n)
		}
	}
	return caps
}

// sectionDiagnostics lists the graph diagnostics that involve name.
func sectionDiagnostics(app *store.Application, name string) []string {
	g, _ := application.DraftNotebook(app)
	var out []string
	for _, d := range g.Diagnostics {
		if slices.Contains(d.Sections, name) {
			out = append(out, d.Kind+": "+d.Message)
		}
	}
	return out
}

func runViewText(rv *application.RunView) string {
	r := rv.Result
	var b strings.Builder
	switch {
	case r.Error != nil:
		fmt.Fprintf(&b, "error %s: %s", r.Error.Code, r.Error.Message)
	case r.Waiting != nil || rv.Waiting != nil:
		b.WriteString("waiting on interrupt")
		if r.Waiting != nil {
			fmt.Fprintf(&b, " %s (handler %s)", r.Waiting.InterruptID, r.Waiting.Handler)
		}
	default:
		b.WriteString("ok")
	}
	if rv.RunStatus != "" {
		fmt.Fprintf(&b, " · run %s %s", rv.RunID, rv.RunStatus)
	}
	fmt.Fprintf(&b, " · %d ms · %d steps", r.DurationMs, r.Steps)
	out := rv.OutputJSON
	if out == "" && r.Output != nil {
		out = string(r.Output)
	}
	if out != "" {
		b.WriteString("\noutput: " + out)
	}
	if r.Stdout != "" {
		b.WriteString("\nstdout:\n" + r.Stdout)
	}
	return b.String()
}

func suiteText(run *store.ApplicationTestSuiteRun) string {
	var b strings.Builder
	fmt.Fprintf(&b, "%s · %d/%d passed · %d ms · candidate %s", run.Status, run.Passed, run.Total, run.DurationMs, run.Candidate)
	for _, r := range run.Results {
		fmt.Fprintf(&b, "\n- %s (%s): %s", r.CaseName, r.CaseID, r.Status)
		if r.ErrorCode != "" || r.ErrorMessage != "" {
			b.WriteString(" — " + strings.TrimSpace(r.ErrorCode+" "+firstLine(r.ErrorMessage)))
		}
		if r.Status != "passed" && (r.ExpectedOutput != "" || r.ActualOutput != "") {
			fmt.Fprintf(&b, "\n  expected: %s\n  actual:   %s", r.ExpectedOutput, r.ActualOutput)
		}
	}
	return b.String()
}

func newApplicationServer(apps Applications, cat Catalog, a service.Actor, id string, develop bool) *mcp.Server {
	inst := appInstructions
	if !develop {
		inst = appInvokeInstructions
	}
	srv := mcp.NewServer(&mcp.Implementation{Name: "calcside-application"}, &mcp.ServerOptions{Instructions: inst})
	addExtensionTool(srv, cat)
	get := func(ctx context.Context) (*application.View, error) { return apps.Get(ctx, a, id) }
	save := func(ctx context.Context, r application.UpdateRequest) (*application.View, error) {
		return apps.Update(ctx, a, id, r)
	}

	mcp.AddTool(srv, &mcp.Tool{Name: "application",
		Description: "Read the application draft: name, versions, status, input/output schema, spec, every section with its entries, defines and reads (name ← provider), plus dependency-graph diagnostics. Read-only."},
		func(ctx context.Context, _ *mcp.CallToolRequest, _ struct{}) (*mcp.CallToolResult, any, error) {
			v, err := get(ctx)
			if err != nil {
				return errText(err), nil, nil
			}
			return text(appOutline(v)), nil, nil
		})
	mcp.AddTool(srv, &mcp.Tool{Name: "invoke",
		Description: "Invoke the published release with a JSON input object (default {}). Returns the same output, stdout and error shape as the REST invoke path. Draft edits and release mutations are unavailable here."},
		func(ctx context.Context, req *mcp.CallToolRequest, in appInvokeArgs) (*mcp.CallToolResult, any, error) {
			input := json.RawMessage(`{}`)
			if raw, ok := rawToolArg(req, "input"); ok {
				input = raw
			}
			rv, err := apps.Invoke(ctx, a, id, input)
			if err != nil {
				return errText(err), nil, nil
			}
			res := text(runViewText(rv))
			res.IsError = rv.Result.Error != nil
			return res, nil, nil
		})
	if !develop {
		return srv
	}
	mcp.AddTool(srv, &mcp.Tool{Name: "read_section",
		Description: "Read one draft section's code by name."},
		func(ctx context.Context, _ *mcp.CallToolRequest, in appSectionArgs) (*mcp.CallToolResult, any, error) {
			v, err := get(ctx)
			if err != nil {
				return errText(err), nil, nil
			}
			for _, s := range v.Application.Sections {
				if s.ID == in.Name {
					return text(fmt.Sprintf("section %s · draft version %d\n%s", s.ID, v.Application.Version, s.Code)), nil, nil
				}
			}
			return errText(service.NotFound("section not found")), nil, nil
		})
	mcp.AddTool(srv, &mcp.Tool{Name: "write_section",
		Description: "Create or replace one draft section WITHOUT running it. Treat sections as modules: one responsibility each, shared helpers/constants in named sections, main orchestrates. Args: name ([a-z][a-z0-9_]{0,47}), code, optional after (\"^\" puts it first; omitted keeps position or appends), optional version. Returns the new draft version and graph diagnostics."},
		func(ctx context.Context, _ *mcp.CallToolRequest, in writeSectionArgs) (*mcp.CallToolResult, any, error) {
			v, err := get(ctx)
			if err != nil {
				return errText(err), nil, nil
			}
			ver, err := draftVersion(in.Version, v.Application)
			if err != nil {
				return errText(err), nil, nil
			}
			r := updateFrom(v.Application, ver)
			idx := slices.IndexFunc(r.Sections, func(s store.ApplicationSection) bool { return s.ID == in.Name })
			sec := store.ApplicationSection{ID: in.Name, Code: in.Code}
			if idx >= 0 && in.After == "" {
				r.Sections[idx] = sec
			} else {
				if idx >= 0 {
					r.Sections = slices.Delete(r.Sections, idx, idx+1)
				}
				at := len(r.Sections)
				switch in.After {
				case "":
				case "^":
					at = 0
				default:
					i := slices.IndexFunc(r.Sections, func(s store.ApplicationSection) bool { return s.ID == in.After })
					if i < 0 {
						return errText(service.Errf(types.ErrCodeBadRequest, "after: section %s not found", in.After)), nil, nil
					}
					at = i + 1
				}
				r.Sections = slices.Insert(r.Sections, at, sec)
			}
			nv, err := save(ctx, r)
			if err != nil {
				return errText(err), nil, nil
			}
			msg := fmt.Sprintf("saved section %s · draft version %d", in.Name, nv.Application.Version)
			for _, d := range sectionDiagnostics(nv.Application, in.Name) {
				msg += "\ndiagnostic " + d
			}
			return text(msg), nil, nil
		})
	mcp.AddTool(srv, &mcp.Tool{Name: "delete_section",
		Description: "Delete one draft section (never main). Optional version guards against concurrent edits."},
		func(ctx context.Context, _ *mcp.CallToolRequest, in deleteSectionArgs) (*mcp.CallToolResult, any, error) {
			if in.Name == "main" {
				return errText(service.BadRequest("the main section cannot be deleted")), nil, nil
			}
			v, err := get(ctx)
			if err != nil {
				return errText(err), nil, nil
			}
			ver, err := draftVersion(in.Version, v.Application)
			if err != nil {
				return errText(err), nil, nil
			}
			r := updateFrom(v.Application, ver)
			idx := slices.IndexFunc(r.Sections, func(s store.ApplicationSection) bool { return s.ID == in.Name })
			if idx < 0 {
				return errText(service.NotFound("section not found")), nil, nil
			}
			r.Sections = slices.Delete(r.Sections, idx, idx+1)
			nv, err := save(ctx, r)
			if err != nil {
				return errText(err), nil, nil
			}
			return text(fmt.Sprintf("deleted section %s · draft version %d", in.Name, nv.Application.Version)), nil, nil
		})
	mcp.AddTool(srv, &mcp.Tool{Name: "update_settings",
		Description: "Change the draft's name, spec (capabilities, modules, secrets refs, policies, limits — the full object replaces the current spec) and/or input_schema / output_schema (JSON Schema objects; clear_input_schema / clear_output_schema reset to the default open object). Omitted fields are unchanged. Optional version guards against concurrent edits."},
		func(ctx context.Context, req *mcp.CallToolRequest, in updateSettingsArgs) (*mcp.CallToolResult, any, error) {
			v, err := get(ctx)
			if err != nil {
				return errText(err), nil, nil
			}
			ver, err := draftVersion(in.Version, v.Application)
			if err != nil {
				return errText(err), nil, nil
			}
			r := updateFrom(v.Application, ver)
			if strings.TrimSpace(in.Name) != "" {
				r.Name = in.Name
			}
			if spec, ok := rawToolArg(req, "spec"); ok {
				r.Spec = spec
			}
			inSchema, hasInSchema := rawToolArg(req, "input_schema")
			outSchema, hasOutSchema := rawToolArg(req, "output_schema")
			r.InputSchema = schemaArg(inSchema, hasInSchema, in.ClearInputSchema, r.InputSchema)
			r.OutputSchema = schemaArg(outSchema, hasOutSchema, in.ClearOutputSchema, r.OutputSchema)
			nv, err := save(ctx, r)
			if err != nil {
				return errText(err), nil, nil
			}
			return text(fmt.Sprintf("saved settings · draft version %d", nv.Application.Version)), nil, nil
		})
	mcp.AddTool(srv, &mcp.Tool{Name: "test",
		Description: "Run the CURRENT draft once in a fresh ephemeral replica (the same boundary a release would get) and return output, stdout and error. input is the JSON object passed to main (default {}). entry names another top-level one-argument function to call as a debug run: input is passed verbatim, no schema checks, no run record. A main run that reaches interrupt.wait reports the waiting interrupt; resolve it in the console Inbox or cover it with a test case."},
		func(ctx context.Context, req *mcp.CallToolRequest, in appTestArgs) (*mcp.CallToolResult, any, error) {
			v, err := get(ctx)
			if err != nil {
				return errText(err), nil, nil
			}
			input := json.RawMessage(`{}`)
			if raw, ok := rawToolArg(req, "input"); ok {
				input = raw
			}
			rv, err := apps.Test(ctx, a, id, v.Application.Version, input, in.Entry)
			if err != nil {
				return errText(err), nil, nil
			}
			res := text(runViewText(rv))
			res.IsError = rv.Result.Error != nil
			return res, nil, nil
		})
	mcp.AddTool(srv, &mcp.Tool{Name: "list_test_cases",
		Description: "List the application's saved test cases (JSON) and the latest full-suite result for the current draft candidate, if any."},
		func(ctx context.Context, _ *mcp.CallToolRequest, _ struct{}) (*mcp.CallToolResult, any, error) {
			cases, latest, err := apps.ListTestCases(ctx, a, id)
			if err != nil {
				return errText(err), nil, nil
			}
			res, err := jsonText(map[string]any{"test_cases": cases, "latest_run": latest})
			return res, nil, err
		})
	mcp.AddTool(srv, &mcp.Tool{Name: "save_test_case",
		Description: "Create a test case, or update one when id is given. Fields: name, description, input (JSON object), interrupts (per interrupt.wait turn: expect_handler, expect_context, context_match_mode exact|subset, resolution resolved|expired, event), expect_status succeeded|error, expected_output (JSON), output_match_mode exact|subset, expected_error_code. A full-suite pass on the current candidate is what the publish gate checks."},
		func(ctx context.Context, req *mcp.CallToolRequest, in saveTestCaseArgs) (*mcp.CallToolResult, any, error) {
			var turns []store.ApplicationTestInterrupt
			if raw, ok := rawToolArg(req, "interrupts"); ok {
				if err := json.Unmarshal(raw, &turns); err != nil {
					return errText(service.Errf(types.ErrCodeBadRequest, "interrupts: %v", err)), nil, nil
				}
			}
			input, _ := rawToolArg(req, "input")
			expectedOutput, _ := rawToolArg(req, "expected_output")
			tc := application.TestCaseInput{
				Name: in.Name, Description: in.Description, Input: input, Interrupts: turns,
				ExpectStatus: in.ExpectStatus, ExpectedOutput: expectedOutput,
				OutputMatchMode: in.OutputMatchMode, ExpectedErrorCode: in.ExpectedErrorCode,
			}
			var out *store.ApplicationTestCase
			var err error
			if in.ID != "" {
				out, err = apps.UpdateTestCase(ctx, a, id, in.ID, tc)
			} else {
				out, err = apps.CreateTestCase(ctx, a, id, tc)
			}
			if err != nil {
				return errText(err), nil, nil
			}
			return text(fmt.Sprintf("saved test case %s (%s)", out.Name, out.ID)), nil, nil
		})
	mcp.AddTool(srv, &mcp.Tool{Name: "delete_test_case",
		Description: "Delete one test case by id."},
		func(ctx context.Context, _ *mcp.CallToolRequest, in testCaseIDArgs) (*mcp.CallToolResult, any, error) {
			if err := apps.DeleteTestCase(ctx, a, id, in.ID); err != nil {
				return errText(err), nil, nil
			}
			return text("deleted"), nil, nil
		})
	mcp.AddTool(srv, &mcp.Tool{Name: "run_test_cases",
		Description: "Run saved test cases against the current draft in fresh sessions: all of them (recorded as the candidate's suite result for the publish gate) or only the given ids. Returns per-case pass/fail with expected vs actual output."},
		func(ctx context.Context, _ *mcp.CallToolRequest, in runTestCasesArgs) (*mcp.CallToolResult, any, error) {
			v, err := get(ctx)
			if err != nil {
				return errText(err), nil, nil
			}
			run, err := apps.RunTestCases(ctx, a, id, v.Application.Version, in.IDs)
			if err != nil {
				return errText(err), nil, nil
			}
			res := text(suiteText(run))
			res.IsError = run.Status != "passed"
			return res, nil, nil
		})
	mcp.AddTool(srv, &mcp.Tool{Name: "check_release",
		Description: "Check whether the current draft is ready to publish: blockers, warnings, candidate digest, drift against the live release, and the latest suite result. Read-only — publishing happens in the console."},
		func(ctx context.Context, _ *mcp.CallToolRequest, _ struct{}) (*mcp.CallToolResult, any, error) {
			v, err := get(ctx)
			if err != nil {
				return errText(err), nil, nil
			}
			rc, err := apps.CheckRelease(ctx, a, id, v.Application.Version)
			if err != nil {
				return errText(err), nil, nil
			}
			res, err := jsonText(rc)
			return res, nil, err
		})
	return srv
}

// ApplicationHandler serves the application development tools pinned to
// one application. It requires an API key that may Configure that
// application — in practice an application-bound develop key.
func ApplicationHandler(apps Applications, ac *access.Checker, appID string, cat Catalog) http.Handler {
	h := mcp.NewStreamableHTTPHandler(func(r *http.Request) *mcp.Server {
		p := auth.FromContext(r.Context())
		if p == nil {
			return nil
		}
		develop := p.KeyDevelop || p.KeyACL.Applications.Edit
		return newApplicationServer(apps, cat, p.Actor(), appID, develop)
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
		act := access.Run
		if p.KeyDevelop || p.KeyACL.Applications.Edit {
			act = access.Configure
		}
		if _, err := ac.Application(r.Context(), p.Actor(), appID, act); err != nil {
			var se *service.Error
			if errors.As(err, &se) && se.Code == types.ErrCodeNotFound {
				writeErr(w, http.StatusNotFound, types.ErrCodeNotFound, "application not found")
				return
			}
			writeErr(w, http.StatusForbidden, types.ErrCodeForbidden, "application MCP requires an application key bound to this application")
			return
		}
		h.ServeHTTP(w, r)
	})
}
