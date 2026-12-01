package mcp

import (
	"context"
	"encoding/json"
	"fmt"

	"github.com/modelcontextprotocol/go-sdk/mcp"

	"calcside/cmd/calcside/internal/service"
	"calcside/cmd/calcside/internal/service/application"
	"calcside/internal/store"
	"calcside/internal/types"
)

type workspaceAppPerms struct {
	view, invoke, create, edit bool
}

type workspaceAppArgs struct {
	ApplicationID string `json:"application_id"`
}

type workspaceAppSectionArgs struct {
	ApplicationID string `json:"application_id"`
	Name          string `json:"name"`
}

type workspaceWriteSectionArgs struct {
	ApplicationID string `json:"application_id"`
	Name          string `json:"name"`
	Code          string `json:"code"`
	After         string `json:"after,omitempty"`
	Version       int64  `json:"version,omitempty"`
}

type workspaceDeleteSectionArgs struct {
	ApplicationID string `json:"application_id"`
	Name          string `json:"name"`
	Version       int64  `json:"version,omitempty"`
}

type workspaceUpdateSettingsArgs struct {
	ApplicationID     string `json:"application_id"`
	Name              string `json:"name,omitempty"`
	Spec              any    `json:"spec,omitempty"`
	InputSchema       any    `json:"input_schema,omitempty"`
	OutputSchema      any    `json:"output_schema,omitempty"`
	ClearInputSchema  bool   `json:"clear_input_schema,omitempty"`
	ClearOutputSchema bool   `json:"clear_output_schema,omitempty"`
	Version           int64  `json:"version,omitempty"`
}

type workspaceAppTestArgs struct {
	ApplicationID string `json:"application_id"`
	Input         any    `json:"input,omitempty"`
	Entry         string `json:"entry,omitempty"`
}

type workspaceSaveTestCaseArgs struct {
	ApplicationID     string           `json:"application_id"`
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

type workspaceTestCaseIDArgs struct {
	ApplicationID string `json:"application_id"`
	ID            string `json:"id"`
}

type workspaceRunTestCasesArgs struct {
	ApplicationID string   `json:"application_id"`
	IDs           []string `json:"ids,omitempty"`
}

type workspaceAppInvokeArgs struct {
	ApplicationID string `json:"application_id"`
	Input         any    `json:"input,omitempty"`
}

func workspaceAppGet(ctx context.Context, apps Applications, a service.Actor, id string) (*application.View, error) {
	if id == "" {
		return nil, service.BadRequest("application_id is required")
	}
	return apps.Get(ctx, a, id)
}

func addWorkspaceApplicationDevTools(srv *mcp.Server, apps Applications, a service.Actor, p workspaceAppPerms) {
	if apps == nil || !p.view {
		return
	}
	mcp.AddTool(srv, &mcp.Tool{Name: "application",
		Description: "Read one application draft: name, versions, status, schemas, spec, sections with entries/defines/reads, and graph diagnostics. Read-only. Use this instead of passing app_ ids to instance notebook tools."},
		func(ctx context.Context, _ *mcp.CallToolRequest, in workspaceAppArgs) (*mcp.CallToolResult, any, error) {
			v, err := workspaceAppGet(ctx, apps, a, in.ApplicationID)
			if err != nil {
				return errText(err), nil, nil
			}
			return text(appOutline(v)), nil, nil
		})
	mcp.AddTool(srv, &mcp.Tool{Name: "read_application_section",
		Description: "Read one application draft section by name. Read-only."},
		func(ctx context.Context, _ *mcp.CallToolRequest, in workspaceAppSectionArgs) (*mcp.CallToolResult, any, error) {
			v, err := workspaceAppGet(ctx, apps, a, in.ApplicationID)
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
	mcp.AddTool(srv, &mcp.Tool{Name: "list_application_test_cases",
		Description: "List one application's saved test cases and latest suite result. Read-only."},
		func(ctx context.Context, _ *mcp.CallToolRequest, in workspaceAppArgs) (*mcp.CallToolResult, any, error) {
			cases, latest, err := apps.ListTestCases(ctx, a, in.ApplicationID)
			if err != nil {
				return errText(err), nil, nil
			}
			res, err := jsonText(map[string]any{"test_cases": cases, "latest_run": latest})
			return res, nil, err
		})
	mcp.AddTool(srv, &mcp.Tool{Name: "check_application_release",
		Description: "Check whether one application draft is ready to publish. Read-only; publishing stays human."},
		func(ctx context.Context, _ *mcp.CallToolRequest, in workspaceAppArgs) (*mcp.CallToolResult, any, error) {
			v, err := workspaceAppGet(ctx, apps, a, in.ApplicationID)
			if err != nil {
				return errText(err), nil, nil
			}
			rc, err := apps.CheckRelease(ctx, a, in.ApplicationID, v.Application.Version)
			if err != nil {
				return errText(err), nil, nil
			}
			res, err := jsonText(rc)
			return res, nil, err
		})
	if !p.edit {
		return
	}
	mcp.AddTool(srv, &mcp.Tool{Name: "write_application_section",
		Description: "Create or replace one application draft section. Sections are modules: one responsibility each, shared helpers/constants in named sections, main orchestrates. Optional after places it (\"^\" first), optional version is CAS."},
		func(ctx context.Context, _ *mcp.CallToolRequest, in workspaceWriteSectionArgs) (*mcp.CallToolResult, any, error) {
			v, err := workspaceAppGet(ctx, apps, a, in.ApplicationID)
			if err != nil {
				return errText(err), nil, nil
			}
			ver, err := draftVersion(in.Version, v.Application)
			if err != nil {
				return errText(err), nil, nil
			}
			r := updateFrom(v.Application, ver)
			idx := -1
			for i, s := range r.Sections {
				if s.ID == in.Name {
					idx = i
					break
				}
			}
			sec := store.ApplicationSection{ID: in.Name, Code: in.Code}
			if idx >= 0 && in.After == "" {
				r.Sections[idx] = sec
			} else {
				if idx >= 0 {
					r.Sections = append(r.Sections[:idx], r.Sections[idx+1:]...)
				}
				at := len(r.Sections)
				switch in.After {
				case "":
				case "^":
					at = 0
				default:
					found := false
					for i, s := range r.Sections {
						if s.ID == in.After {
							at = i + 1
							found = true
							break
						}
					}
					if !found {
						return errText(service.Errf(types.ErrCodeBadRequest, "after: section %s not found", in.After)), nil, nil
					}
				}
				r.Sections = append(r.Sections[:at], append([]store.ApplicationSection{sec}, r.Sections[at:]...)...)
			}
			nv, err := apps.Update(ctx, a, in.ApplicationID, r)
			if err != nil {
				return errText(err), nil, nil
			}
			return text(fmt.Sprintf("saved section %s · draft version %d", in.Name, nv.Application.Version)), nil, nil
		})
	mcp.AddTool(srv, &mcp.Tool{Name: "delete_application_section",
		Description: "Delete one application draft section; main cannot be deleted. Optional version is CAS."},
		func(ctx context.Context, _ *mcp.CallToolRequest, in workspaceDeleteSectionArgs) (*mcp.CallToolResult, any, error) {
			if in.Name == "main" {
				return errText(service.BadRequest("the main section cannot be deleted")), nil, nil
			}
			v, err := workspaceAppGet(ctx, apps, a, in.ApplicationID)
			if err != nil {
				return errText(err), nil, nil
			}
			ver, err := draftVersion(in.Version, v.Application)
			if err != nil {
				return errText(err), nil, nil
			}
			r := updateFrom(v.Application, ver)
			idx := -1
			for i, s := range r.Sections {
				if s.ID == in.Name {
					idx = i
					break
				}
			}
			if idx < 0 {
				return errText(service.NotFound("section not found")), nil, nil
			}
			r.Sections = append(r.Sections[:idx], r.Sections[idx+1:]...)
			nv, err := apps.Update(ctx, a, in.ApplicationID, r)
			if err != nil {
				return errText(err), nil, nil
			}
			return text(fmt.Sprintf("deleted section %s · draft version %d", in.Name, nv.Application.Version)), nil, nil
		})
	mcp.AddTool(srv, &mcp.Tool{Name: "update_application_settings",
		Description: "Change one application's name, spec, input_schema or output_schema. Omitted fields stay unchanged; clear_* resets a schema; optional version is CAS."},
		func(ctx context.Context, req *mcp.CallToolRequest, in workspaceUpdateSettingsArgs) (*mcp.CallToolResult, any, error) {
			v, err := workspaceAppGet(ctx, apps, a, in.ApplicationID)
			if err != nil {
				return errText(err), nil, nil
			}
			ver, err := draftVersion(in.Version, v.Application)
			if err != nil {
				return errText(err), nil, nil
			}
			r := updateFrom(v.Application, ver)
			if in.Name != "" {
				r.Name = in.Name
			}
			if raw, ok := rawToolArg(req, "spec"); ok {
				r.Spec = raw
			}
			if raw, ok := rawToolArg(req, "input_schema"); ok {
				r.InputSchema = raw
			}
			if raw, ok := rawToolArg(req, "output_schema"); ok {
				r.OutputSchema = raw
			}
			if in.ClearInputSchema {
				r.InputSchema = nil
			}
			if in.ClearOutputSchema {
				r.OutputSchema = nil
			}
			nv, err := apps.Update(ctx, a, in.ApplicationID, r)
			if err != nil {
				return errText(err), nil, nil
			}
			return text(fmt.Sprintf("saved settings · draft version %d", nv.Application.Version)), nil, nil
		})
	mcp.AddTool(srv, &mcp.Tool{Name: "test_application",
		Description: "Run one application's current draft once. input is the JSON object; entry calls another top-level one-argument function as a debug run."},
		func(ctx context.Context, req *mcp.CallToolRequest, in workspaceAppTestArgs) (*mcp.CallToolResult, any, error) {
			v, err := workspaceAppGet(ctx, apps, a, in.ApplicationID)
			if err != nil {
				return errText(err), nil, nil
			}
			input := json.RawMessage(`{}`)
			if raw, ok := rawToolArg(req, "input"); ok {
				input = raw
			}
			rv, err := apps.Test(ctx, a, in.ApplicationID, v.Application.Version, input, in.Entry)
			if err != nil {
				return errText(err), nil, nil
			}
			res := text(runViewText(rv))
			res.IsError = rv.Result.Error != nil
			return res, nil, nil
		})
	mcp.AddTool(srv, &mcp.Tool{Name: "save_application_test_case",
		Description: "Create or update one application test case. A full-suite pass on the current candidate is the publish gate."},
		func(ctx context.Context, req *mcp.CallToolRequest, in workspaceSaveTestCaseArgs) (*mcp.CallToolResult, any, error) {
			var turns []store.ApplicationTestInterrupt
			if raw, ok := rawToolArg(req, "interrupts"); ok {
				if err := json.Unmarshal(raw, &turns); err != nil {
					return errText(service.Errf(types.ErrCodeBadRequest, "interrupts: %v", err)), nil, nil
				}
			}
			input, _ := rawToolArg(req, "input")
			expected, _ := rawToolArg(req, "expected_output")
			tc := application.TestCaseInput{Name: in.Name, Description: in.Description, Input: input, Interrupts: turns,
				ExpectStatus: in.ExpectStatus, ExpectedOutput: expected, OutputMatchMode: in.OutputMatchMode, ExpectedErrorCode: in.ExpectedErrorCode}
			var out *store.ApplicationTestCase
			var err error
			if in.ID != "" {
				out, err = apps.UpdateTestCase(ctx, a, in.ApplicationID, in.ID, tc)
			} else {
				out, err = apps.CreateTestCase(ctx, a, in.ApplicationID, tc)
			}
			if err != nil {
				return errText(err), nil, nil
			}
			return text(fmt.Sprintf("saved test case %s (%s)", out.Name, out.ID)), nil, nil
		})
	mcp.AddTool(srv, &mcp.Tool{Name: "delete_application_test_case",
		Description: "Delete one application test case by id."},
		func(ctx context.Context, _ *mcp.CallToolRequest, in workspaceTestCaseIDArgs) (*mcp.CallToolResult, any, error) {
			if err := apps.DeleteTestCase(ctx, a, in.ApplicationID, in.ID); err != nil {
				return errText(err), nil, nil
			}
			return text("deleted"), nil, nil
		})
	mcp.AddTool(srv, &mcp.Tool{Name: "run_application_test_cases",
		Description: "Run one application's saved test cases against the current draft; all or the given ids. Returns per-case pass/fail."},
		func(ctx context.Context, _ *mcp.CallToolRequest, in workspaceRunTestCasesArgs) (*mcp.CallToolResult, any, error) {
			v, err := workspaceAppGet(ctx, apps, a, in.ApplicationID)
			if err != nil {
				return errText(err), nil, nil
			}
			run, err := apps.RunTestCases(ctx, a, in.ApplicationID, v.Application.Version, in.IDs)
			if err != nil {
				return errText(err), nil, nil
			}
			res := text(suiteText(run))
			res.IsError = run.Status != "passed"
			return res, nil, nil
		})
	if p.invoke {
		mcp.AddTool(srv, &mcp.Tool{Name: "invoke_application",
			Description: "Invoke one application's published release with a JSON input object. Draft edits are separate; publishing stays human."},
			func(ctx context.Context, req *mcp.CallToolRequest, in workspaceAppInvokeArgs) (*mcp.CallToolResult, any, error) {
				input := json.RawMessage(`{}`)
				if raw, ok := rawToolArg(req, "input"); ok {
					input = raw
				}
				rv, err := apps.Invoke(ctx, a, in.ApplicationID, input)
				if err != nil {
					return errText(err), nil, nil
				}
				res := text(runViewText(rv))
				res.IsError = rv.Result.Error != nil
				return res, nil, nil
			})
	}
}
