package ext_test

import (
	"context"
	"encoding/json"
	"io"
	"net/http"
	"net/http/httptest"
	"strings"
	"sync"
	"testing"
	"time"

	"calcside/internal/capability"
	"calcside/internal/capability/ext"
	capnet "calcside/internal/capability/net"
	"calcside/internal/engine"
	"calcside/internal/secrets"
)

type metaHook struct {
	mu    sync.Mutex
	metas map[string][]map[string]any
}

func (h *metaHook) Name() string { return "meta-capture" }
func (h *metaHook) Before(context.Context, *capability.Call) error {
	return nil
}
func (h *metaHook) After(_ context.Context, call *capability.Call, res *capability.Result) error {
	h.mu.Lock()
	if h.metas == nil {
		h.metas = map[string][]map[string]any{}
	}
	h.metas[string(call.Op)] = append(h.metas[string(call.Op)], res.Meta)
	h.mu.Unlock()
	return nil
}

func TestLLMToolCallingAllProvidersAndAgentLoop(t *testing.T) {
	type provCase struct {
		name      string
		source    string
		model     string
		turn1Resp string
		turn2Resp string
		checkReq1 func(t *testing.T, body map[string]any)
		checkReq2 func(t *testing.T, body map[string]any)
	}
	cases := []provCase{
		{
			name:   "openai",
			source: "contrib/llm-openai@0.1.0",
			model:  "gpt-6.1-sol",
			turn1Resp: `{
				"status": "completed",
				"output": [
					{"type": "function_call", "call_id": "call_1", "name": "github__get_repo", "arguments": "{\"owner\":\"octocat\",\"repo\":\"hello\"}"}
				],
				"usage": {"input_tokens": 12, "output_tokens": 8}
			}`,
			turn2Resp: `{
				"status": "completed",
				"output": [{"type": "message", "content": [{"type": "output_text", "text": "octocat/hello has 42 stars"}]}],
				"usage": {"input_tokens": 20, "output_tokens": 6}
			}`,
			checkReq1: func(t *testing.T, body map[string]any) {
				tools, _ := body["tools"].([]any)
				if len(tools) != 1 {
					t.Fatalf("openai req1 tools=%v", body["tools"])
				}
			},
			checkReq2: func(t *testing.T, body map[string]any) {
				raw, _ := json.Marshal(body["input"])
				if !strings.Contains(string(raw), `"function_call_output"`) {
					t.Fatalf("openai req2 missing function_call_output: %s", raw)
				}
			},
		},
		{
			name:   "compat",
			source: "contrib/llm-openai-compat@0.1.0",
			model:  "local-m",
			turn1Resp: `{
				"choices": [{
					"finish_reason": "tool_calls",
					"message": {
						"role": "assistant",
						"content": null,
						"tool_calls": [{"id": "call_1", "type": "function", "function": {"name": "github__get_repo", "arguments": "{\"owner\":\"octocat\",\"repo\":\"hello\"}"}}]
					}
				}],
				"usage": {"prompt_tokens": 12, "completion_tokens": 8}
			}`,
			turn2Resp: `{
				"choices": [{"finish_reason": "stop", "message": {"role": "assistant", "content": "octocat/hello has 42 stars"}}],
				"usage": {"prompt_tokens": 20, "completion_tokens": 6}
			}`,
			checkReq1: func(t *testing.T, body map[string]any) {
				tools, _ := body["tools"].([]any)
				if len(tools) != 1 {
					t.Fatalf("compat req1 tools=%v", body["tools"])
				}
			},
			checkReq2: func(t *testing.T, body map[string]any) {
				raw, _ := json.Marshal(body["messages"])
				if !strings.Contains(string(raw), `"role":"tool"`) {
					t.Fatalf("compat req2 missing tool role: %s", raw)
				}
			},
		},
		{
			name:   "anthropic",
			source: "contrib/llm-anthropic@0.1.0",
			model:  "claude-4-sonnet",
			turn1Resp: `{
				"stop_reason": "tool_use",
				"content": [
					{"type": "tool_use", "id": "toolu_1", "name": "github__get_repo", "input": {"owner": "octocat", "repo": "hello"}}
				],
				"usage": {"input_tokens": 12, "output_tokens": 8}
			}`,
			turn2Resp: `{
				"stop_reason": "end_turn",
				"content": [{"type": "text", "text": "octocat/hello has 42 stars"}],
				"usage": {"input_tokens": 20, "output_tokens": 6}
			}`,
			checkReq1: func(t *testing.T, body map[string]any) {
				tools, _ := body["tools"].([]any)
				if len(tools) != 1 {
					t.Fatalf("anthropic req1 tools=%v", body["tools"])
				}
			},
			checkReq2: func(t *testing.T, body map[string]any) {
				raw, _ := json.Marshal(body["messages"])
				if !strings.Contains(string(raw), `"tool_result"`) {
					t.Fatalf("anthropic req2 missing tool_result: %s", raw)
				}
			},
		},
		{
			name:   "gemini",
			source: "contrib/llm-gemini@0.1.0",
			model:  "gemini-2.5-pro",
			turn1Resp: `{
				"candidates": [{
					"finishReason": "STOP",
					"content": {"role": "model", "parts": [{"functionCall": {"name": "github__get_repo", "args": {"owner": "octocat", "repo": "hello"}}}]}
				}],
				"usageMetadata": {"promptTokenCount": 12, "candidatesTokenCount": 8}
			}`,
			turn2Resp: `{
				"candidates": [{
					"finishReason": "STOP",
					"content": {"role": "model", "parts": [{"text": "octocat/hello has 42 stars"}]}
				}],
				"usageMetadata": {"promptTokenCount": 20, "candidatesTokenCount": 6}
			}`,
			checkReq1: func(t *testing.T, body map[string]any) {
				if body["tools"] == nil || body["toolConfig"] == nil {
					t.Fatalf("gemini req1 missing tools/toolConfig: %v", body)
				}
			},
			checkReq2: func(t *testing.T, body map[string]any) {
				raw, _ := json.Marshal(body["contents"])
				if !strings.Contains(string(raw), `"functionResponse"`) {
					t.Fatalf("gemini req2 missing functionResponse: %s", raw)
				}
			},
		},
	}

	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			turn := 0
			llmSrv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
				turn++
				raw, _ := io.ReadAll(r.Body)
				var body map[string]any
				_ = json.Unmarshal(raw, &body)
				w.Header().Set("Content-Type", "application/json")
				if turn == 1 {
					tc.checkReq1(t, body)
					_, _ = w.Write([]byte(tc.turn1Resp))
					return
				}
				tc.checkReq2(t, body)
				_, _ = w.Write([]byte(tc.turn2Resp))
			}))
			defer llmSrv.Close()

			ghSrv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
				w.Header().Set("Content-Type", "application/json")
				_, _ = w.Write([]byte(`{"full_name":"octocat/hello","description":"hi","default_branch":"main","stargazers_count":42,"private":false}`))
			}))
			defer ghSrv.Close()

			reg := capability.NewRegistry()
			limits := capability.ServerLimits{SecretsAllowHTTP: true}
			nf := capnet.Factory()
			reg.Register(nf)
			ef := ext.Factory(ext.Options{LocalRoots: []string{contribRoot, t.TempDir()}})
			reg.Register(ef)

			hosts := []string{
				strings.TrimPrefix(llmSrv.URL, "http://"),
				strings.TrimPrefix(ghSrv.URL, "http://"),
			}
			netJSON, _ := json.Marshal(map[string]any{"allow_hosts": hosts, "methods": []string{"GET", "POST"}, "max_response_bytes": 1 << 20})
			netCfg, err := nf.Validate(netJSON, limits)
			if err != nil {
				t.Fatal(err)
			}
			spec, _ := json.Marshal(map[string]any{
				"llm": map[string]any{
					"source": "contrib/llm@0.1.0",
					"llm": []any{map[string]any{
						"name":   tc.name,
						"source": tc.source,
						"models": []any{tc.model},
						"config": map[string]any{"base_url": llmSrv.URL, "api_key": "{{secrets.KEY}}"},
					}},
				},
				"github": map[string]any{
					"source": "contrib/github@0.2.0",
					"config": map[string]any{"base_url": ghSrv.URL, "token": ""},
				},
			})
			extCfg, err := ef.Validate(spec, limits)
			if err != nil {
				t.Fatal(err)
			}
			secs := secrets.NewSet()
			secs.Add("KEY", []byte("test-api-key"), nil)
			mh := &metaHook{}
			s, err := engine.NewSession(engine.SessionDeps{
				Context: context.Background(), Registry: reg, Limits: limits, Hooks: []capability.Hook{mh}, Secrets: secs,
			}, engine.SessionCreation{
				InstanceID: "ins", Capabilities: map[string]any{"net": netCfg, "ext": extCfg},
				MaxSteps: 1 << 20, MaxOutputBytes: 1 << 20,
			})
			if err != nil {
				t.Fatal(err)
			}
			defer s.Close()

			script := `
tools = ext.llm.extension_tools("github", ops=["get_repo"])
messages = [{"role": "user", "content": "How many stars does octocat/hello have?"}]
answer = ""
for _ in range(4):
    res = ext.llm.respond("` + tc.name + `", messages, model="` + tc.model + `", options={"tools": tools, "tool_choice": "auto"})
    if res["finish_reason"] == "tool_calls":
        messages.append({"role": "assistant", "content": res["text"], "tool_calls": res["tool_calls"]})
        for tc in res["tool_calls"]:
            if tc["name"] == "github__get_repo":
                out = ext.github.get_repo(tc["arguments"]["owner"], tc["arguments"]["repo"])
                messages.append(ext.llm.tool_result(tc["id"], tc["name"], out))
    else:
        answer = res["text"]
        break
print(answer)
`
			eng := engine.New(2)
			res := eng.Exec(context.Background(), s, "x", script, 10*time.Second, 1<<20, s.Out.String)
			if res.Error != nil {
				t.Fatalf("exec error: %+v", res.Error)
			}
			if strings.TrimSpace(res.Output) != "octocat/hello has 42 stars" {
				t.Fatalf("unexpected output: %q", res.Output)
			}
			// Verify hook/audit metadata recorded tool_calls_count and tool_names without leaking prompt or arguments.
			sawToolAudit := false
			for _, m := range mh.metas["llm.respond"] {
				rawMeta, _ := json.Marshal(m)
				if strings.Contains(string(rawMeta), "octocat") {
					t.Fatalf("audit leaked prompt/arguments: %s", rawMeta)
				}
				if cnt, ok := m["tool_calls_count"].(int); ok && cnt == 1 {
					sawToolAudit = true
				}
			}
			if !sawToolAudit {
				t.Fatalf("expected llm.respond meta with tool_calls_count=1, got %+v", mh.metas["llm.respond"])
			}
		})
	}
}
