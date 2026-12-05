package api

import (
	"encoding/json"
	"fmt"
	"strings"
	"testing"
)

func TestApplicationTestCasesAndPublishGate(t *testing.T) {
	e := newEnv(t)
	cookiesA := login(e, "a@x.com")
	cookiesB := login(e, "b@x.com")
	csrf := map[string]string{"X-Requested-With": "calcside"}

	appCode := `def main(inp):
    amt = inp.get("amount", 0)
    if amt <= 0:
        return {"status": "rejected", "reason": "non_positive"}
    data = fs.read("/config.txt")
    return {"status": "approved", "amount": amt, "config": data}
`
	createBody, _ := json.Marshal(map[string]any{
		"name":     "ApprovalFlow",
		"sections": []map[string]string{{"id": "main", "code": appCode}},
		"spec":     map[string]any{"capabilities": map[string]any{"fs": map[string]any{}}},
	})
	code, m, raw := e.req("POST", "/api/v1/applications", string(createBody), csrf, cookiesA)
	if code != 200 {
		t.Fatalf("create app: %d %s", code, raw)
	}
	appID := m["application"].(map[string]any)["id"].(string)

	// 1. Create a test case using test.monkey_patch + assert.*
	tc1Body, _ := json.Marshal(map[string]any{
		"name":        "Approved with monkeypatched fs",
		"description": "Mocks fs.read so no real file is needed",
		"code": `def fake_read(path):
    assert.eq(path, "/config.txt")
    return "prod"

test.monkey_patch(target=fs.read, handler=fake_read)
res = main({"amount": 500})
assert.eq(res["status"], "approved")
assert.eq(res["amount"], 500)
assert.eq(res["config"], "prod")
print("passed-tc1")
`,
	})
	code, c1m, raw := e.req("POST", "/api/v1/applications/"+appID+"/test-cases", string(tc1Body), csrf, cookiesA)
	if code != 201 {
		t.Fatalf("create tc1: %d %s", code, raw)
	}
	tc1ID := c1m["test_case"].(map[string]any)["id"].(string)

	// 2. Create a second passing test case.
	tc2Body, _ := json.Marshal(map[string]any{
		"name": "Reject non-positive",
		"code": `res = main({"amount": 0})
assert.eq(res["status"], "rejected")
assert.eq(res["reason"], "non_positive")
`,
	})
	code, c2m, raw := e.req("POST", "/api/v1/applications/"+appID+"/test-cases", string(tc2Body), csrf, cookiesA)
	if code != 201 {
		t.Fatalf("create tc2: %d %s", code, raw)
	}
	tc2ID := c2m["test_case"].(map[string]any)["id"].(string)

	// Cross-user isolation on all 5 test-case endpoints.
	for _, tc := range []struct{ name, method, path, body string }{
		{"list", "GET", "/api/v1/applications/" + appID + "/test-cases", ""},
		{"create", "POST", "/api/v1/applications/" + appID + "/test-cases", `{"name":"x","code":"assert.true(True)"}`},
		{"update", "PUT", "/api/v1/applications/" + appID + "/test-cases/" + tc1ID, `{"name":"x","code":"assert.true(True)"}`},
		{"delete", "DELETE", "/api/v1/applications/" + appID + "/test-cases/" + tc1ID, ""},
		{"run", "POST", "/api/v1/applications/" + appID + "/test-cases/run", `{"version":1}`},
	} {
		c, _, _ := e.req(tc.method, tc.path, tc.body, csrf, cookiesB)
		if c != 404 {
			t.Fatalf("%s foreign workspace: got %d, want 404", tc.name, c)
		}
	}

	// 3. Publish BEFORE running test cases must be rejected (400).
	code, ck, raw := e.req("POST", "/api/v1/applications/"+appID+"/release/check", `{"version":1}`, csrf, cookiesA)
	if code != 200 || int(ck["test_case_count"].(float64)) != 2 {
		t.Fatalf("check with 2 test cases: %d %s", code, raw)
	}
	cand := ck["candidate"].(string)
	code, _, raw = e.req("POST", "/api/v1/applications/"+appID+"/publish",
		fmt.Sprintf(`{"version":1,"expected_base":"","candidate":%q}`, cand), csrf, cookiesA)
	if code != 400 {
		t.Fatalf("publish before running tests: got %d (%s), want 400", code, raw)
	}

	// 4. Add a failing test case (assertion_failed) -> suite fails -> publish still rejected.
	tc3Body, _ := json.Marshal(map[string]any{
		"name": "Wrong assertion",
		"code": `res = main({"amount": 0})
assert.eq(res["status"], "approved")
`,
	})
	code, c3m, raw := e.req("POST", "/api/v1/applications/"+appID+"/test-cases", string(tc3Body), csrf, cookiesA)
	if code != 201 {
		t.Fatalf("create tc3: %d %s", code, raw)
	}
	tc3ID := c3m["test_case"].(map[string]any)["id"].(string)

	code, runFail, raw := e.req("POST", "/api/v1/applications/"+appID+"/test-cases/run", `{"version":1}`, csrf, cookiesA)
	if code != 200 || runFail["status"] != "failed" || int(runFail["passed"].(float64)) != 2 || int(runFail["failed"].(float64)) != 1 {
		t.Fatalf("expected 2 passed / 1 failed: %d %s", code, raw)
	}
	results := runFail["results"].([]any)
	r3 := results[2].(map[string]any)
	if r3["error_code"] != "assertion_failed" || !strings.Contains(r3["error_message"].(string), `expected "approved"`) {
		t.Fatalf("unexpected tc3 failure: %+v", r3)
	}
	code, _, raw = e.req("POST", "/api/v1/applications/"+appID+"/publish",
		fmt.Sprintf(`{"version":1,"expected_base":"","candidate":%q}`, cand), csrf, cookiesA)
	if code != 400 {
		t.Fatalf("publish with failing test suite: got %d (%s), want 400", code, raw)
	}

	// 5. Fix tc3 -> re-run full suite -> all 3 pass -> publish succeeds!
	tc3Fix, _ := json.Marshal(map[string]any{
		"name": "Reject non-positive fixed",
		"code": `res = main({"amount": 0})
assert.eq(res["status"], "rejected")
`,
	})
	code, _, raw = e.req("PUT", "/api/v1/applications/"+appID+"/test-cases/"+tc3ID, string(tc3Fix), csrf, cookiesA)
	if code != 200 {
		t.Fatalf("update tc3: %d %s", code, raw)
	}
	code, runPass, raw := e.req("POST", "/api/v1/applications/"+appID+"/test-cases/run", `{"version":1}`, csrf, cookiesA)
	if code != 200 || runPass["status"] != "passed" || int(runPass["passed"].(float64)) != 3 || int(runPass["failed"].(float64)) != 0 {
		t.Fatalf("expected 3 passed: %d %s", code, raw)
	}

	// Check now includes latest_test_run for this exact candidate.
	code, ck2, raw := e.req("POST", "/api/v1/applications/"+appID+"/release/check", `{"version":1}`, csrf, cookiesA)
	if code != 200 || ck2["latest_test_run"] == nil {
		t.Fatalf("check after passing suite: %d %s", code, raw)
	}

	code, _, raw = e.req("POST", "/api/v1/applications/"+appID+"/publish",
		fmt.Sprintf(`{"version":1,"expected_base":"","candidate":%q,"note":"tested release"}`, cand), csrf, cookiesA)
	if code != 202 {
		t.Fatalf("publish after passing suite: %d %s", code, raw)
	}

	// Cleanup delete check.
	code, _, raw = e.req("DELETE", "/api/v1/applications/"+appID+"/test-cases/"+tc2ID, "", csrf, cookiesA)
	if code != 200 {
		t.Fatalf("delete tc2: %d %s", code, raw)
	}
}
