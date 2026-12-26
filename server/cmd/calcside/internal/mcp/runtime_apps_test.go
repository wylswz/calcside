package mcp

import (
	"context"
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"testing"

	sdkmcp "github.com/modelcontextprotocol/go-sdk/mcp"

	"calcside/cmd/calcside/internal/auth"
	"calcside/cmd/calcside/internal/service"
	"calcside/cmd/calcside/internal/service/application"
	"calcside/internal/runtime"
	"calcside/internal/store"
	"calcside/internal/types"
)

type runtimeAppsFake struct {
	apps       map[string]*application.View
	order      []string
	lastInvoke struct {
		id    string
		input json.RawMessage
	}
}

func (f *runtimeAppsFake) Get(_ context.Context, _ service.Actor, id string) (*application.View, error) {
	v, ok := f.apps[id]
	if !ok {
		return nil, service.NotFound("not found")
	}
	return v, nil
}
func (f *runtimeAppsFake) List(_ context.Context, _ service.Actor, _ string, _ int) ([]*application.View, error) {
	out := make([]*application.View, 0, len(f.order))
	for _, id := range f.order {
		out = append(out, f.apps[id])
	}
	return out, nil
}
func (f *runtimeAppsFake) Invoke(_ context.Context, _ service.Actor, id string, input json.RawMessage) (*application.RunView, error) {
	f.lastInvoke.id = id
	f.lastInvoke.input = append(json.RawMessage(nil), input...)
	return &application.RunView{
		RunID:      "run_1",
		RunStatus:  "succeeded",
		OutputJSON: `{"echo":` + string(input) + `}`,
		Result:     runtime.ProgramResult{Output: input, DurationMs: 5, Steps: 1},
	}, nil
}
func (f *runtimeAppsFake) Update(context.Context, service.Actor, string, application.UpdateRequest) (*application.View, error) {
	return nil, service.BadRequest("unused")
}
func (f *runtimeAppsFake) Test(context.Context, service.Actor, string, int64, json.RawMessage, string) (*application.RunView, error) {
	return nil, service.BadRequest("unused")
}
func (f *runtimeAppsFake) ListTestCases(context.Context, service.Actor, string) ([]*store.ApplicationTestCase, *store.ApplicationTestSuiteRun, error) {
	return nil, nil, nil
}
func (f *runtimeAppsFake) CreateTestCase(context.Context, service.Actor, string, application.TestCaseInput) (*store.ApplicationTestCase, error) {
	return nil, service.BadRequest("unused")
}
func (f *runtimeAppsFake) UpdateTestCase(context.Context, service.Actor, string, string, application.TestCaseInput) (*store.ApplicationTestCase, error) {
	return nil, service.BadRequest("unused")
}
func (f *runtimeAppsFake) DeleteTestCase(context.Context, service.Actor, string, string) error {
	return nil
}
func (f *runtimeAppsFake) RunTestCases(context.Context, service.Actor, string, int64, []string) (*store.ApplicationTestSuiteRun, error) {
	return nil, service.BadRequest("unused")
}
func (f *runtimeAppsFake) CheckRelease(context.Context, service.Actor, string, int64) (*application.ReleaseCheckResult, error) {
	return nil, service.BadRequest("unused")
}
func (f *runtimeAppsFake) Create(context.Context, service.Actor, application.CreateRequest) (*application.View, error) {
	return nil, service.BadRequest("unused")
}

func TestRuntimeAppsGatewayExposesPublishedAppsAsTypedTools(t *testing.T) {
	fake := &runtimeAppsFake{
		order: []string{"app_pub1", "app_draft", "app_pub2"},
		apps: map[string]*application.View{
			"app_pub1": {
				Application: &store.Application{
					ID:               "app_pub1",
					Name:             "GitHub Issue Triage",
					Version:          3,
					PublishedVersion: 2,
					InputSchema:      json.RawMessage(`{"type":"object","properties":{"draft_only":{"type":"string"}}}`),
				},
				Status:               "ready",
				ReleaseID:            "rel_1",
				PublishedInputSchema: json.RawMessage(`{"type":"object","properties":{"repo":{"type":"string"},"issue":{"type":"integer"}},"required":["repo","issue"]}`),
			},
			"app_draft": {
				Application: &store.Application{
					ID:               "app_draft",
					Name:             "Unpublished Draft",
					Version:          1,
					PublishedVersion: 0,
				},
				Status: "draft",
			},
			"app_pub2": {
				Application: &store.Application{
					ID:               "app_pub2",
					Name:             "GitHub Issue Triage",
					Version:          1,
					PublishedVersion: 1,
				},
				Status:    "ready",
				ReleaseID: "rel_2",
			},
		},
	}

	p := &auth.Principal{User: &store.User{ID: "u1"}, Kind: types.AuthAPIKey, KeyWorkspaceID: "ws_1", KeyID: "key_1"}
	h := http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		RuntimeAppsHandler(fake, nil).ServeHTTP(w, r.WithContext(auth.WithPrincipal(r.Context(), p)))
	})
	ts := httptest.NewServer(h)
	defer ts.Close()

	client := sdkmcp.NewClient(&sdkmcp.Implementation{Name: "test"}, nil)
	sess, err := client.Connect(context.Background(), &sdkmcp.StreamableClientTransport{Endpoint: ts.URL}, nil)
	if err != nil {
		t.Fatalf("connect: %v", err)
	}
	defer sess.Close()

	list, err := sess.ListTools(context.Background(), nil)
	if err != nil {
		t.Fatalf("list tools: %v", err)
	}
	if len(list.Tools) != 2 {
		t.Fatalf("expected 2 published app tools, got %d: %+v", len(list.Tools), list.Tools)
	}
	// Duplicate names disambiguate with short app id suffix.
	toolByName := map[string]*sdkmcp.Tool{}
	for _, tl := range list.Tools {
		toolByName[tl.Name] = tl
	}
	t1 := toolByName["github_issue_triage_pub1"]
	if t1 == nil {
		t.Fatalf("expected disambiguated tool github_issue_triage_pub1, got %v", toolByName)
	}
	schemaBytes, _ := json.Marshal(t1.InputSchema)
	if string(schemaBytes) == "" || !json.Valid(schemaBytes) {
		t.Fatalf("invalid input schema: %s", schemaBytes)
	}
	var schemaMap map[string]any
	_ = json.Unmarshal(schemaBytes, &schemaMap)
	props, _ := schemaMap["properties"].(map[string]any)
	if _, ok := props["repo"]; !ok {
		t.Fatalf("expected published schema property 'repo', got %s", schemaBytes)
	}
	if _, ok := props["draft_only"]; ok {
		t.Fatalf("draft-only schema leaked into runtime MCP: %s", schemaBytes)
	}

	res, err := sess.CallTool(context.Background(), &sdkmcp.CallToolParams{
		Name:      "github_issue_triage_pub1",
		Arguments: map[string]any{"repo": "wylswz/calcside", "issue": 66},
	})
	if err != nil {
		t.Fatalf("call tool: %v", err)
	}
	if res.IsError {
		t.Fatalf("unexpected tool error: %+v", res.Content)
	}
	if fake.lastInvoke.id != "app_pub1" {
		t.Fatalf("expected invoke app_pub1, got %s", fake.lastInvoke.id)
	}
}

func TestRuntimeAppsHandlerAuthGuards(t *testing.T) {
	fake := &runtimeAppsFake{}
	cases := []struct {
		name string
		p    *auth.Principal
		want int
	}{
		{"unauthenticated", nil, http.StatusUnauthorized},
		{"session cookie", &auth.Principal{User: &store.User{ID: "u1"}, Kind: types.AuthSession}, http.StatusForbidden},
		{"view-only key", &auth.Principal{User: &store.User{ID: "u1"}, Kind: types.AuthAPIKey, KeyWorkspaceID: "ws_1", KeyID: "k1", KeyViewOnly: true}, http.StatusForbidden},
		{"app-bound key redirected", &auth.Principal{User: &store.User{ID: "u1"}, Kind: types.AuthAPIKey, KeyWorkspaceID: "ws_1", KeyID: "k1", KeyBoundID: "app_123"}, http.StatusForbidden},
		{"instance-bound key redirected", &auth.Principal{User: &store.User{ID: "u1"}, Kind: types.AuthAPIKey, KeyWorkspaceID: "ws_1", KeyID: "k1", KeyBoundID: "ins_123"}, http.StatusForbidden},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			req := httptest.NewRequest(http.MethodPost, "/mcp/apps", nil)
			if tc.p != nil {
				req = req.WithContext(auth.WithPrincipal(req.Context(), tc.p))
			}
			rec := httptest.NewRecorder()
			RuntimeAppsHandler(fake, nil).ServeHTTP(rec, req)
			if rec.Code != tc.want {
				t.Fatalf("status=%d want=%d body=%s", rec.Code, tc.want, rec.Body.String())
			}
		})
	}
}
