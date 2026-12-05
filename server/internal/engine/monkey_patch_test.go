package engine

import (
	"context"
	"encoding/json"
	"strings"
	"testing"
	"time"

	"calcside/internal/capability"
	capfs "calcside/internal/capability/fs"
	"calcside/internal/serving"
	"github.com/stretchr/testify/assert"
)

func TestMonkeyPatch(t *testing.T) {
	engine := New(4)
	sess, buf := newSession(t, nil, 100)

	code := `

def fake_parser(text):
    return {"foo": "bar"}

test.monkey_patch(target = url.parse, handler = fake_parser)
print(url.parse("random"))
	`

	res := engine.Exec(
		t.Context(), sess, "1", code, time.Hour, 1000, func() string { return buf.String() },
	)

	assert.Nil(t, res.Error)
	assert.Equal(t, `{"foo": "bar"}
`, res.Output)
}

func TestMonkeyPatchCapability(t *testing.T) {
	engine := New(4)
	sess, buf := newSession(t, nil, 1024)

	code := `
def fake_read(path):
    return "mocked:" + path

test.monkey_patch(target = fs.read, handler = fake_read)
print(fs.read("/missing.txt"))
`

	res := engine.Exec(
		t.Context(), sess, "cap", code, time.Hour, 1000, func() string { return buf.String() },
	)

	assert.Nil(t, res.Error)
	assert.Equal(t, "mocked:/missing.txt\n", res.Output)
}

func TestInvokeProgramWithTestCodeAndAssert(t *testing.T) {
	eng := New(4)
	reg := capability.NewRegistry()
	reg.Register(capfs.Factory())
	deps := SessionDeps{
		Registry: reg,
		Limits:   capability.ServerLimits{MaxFSQuotaBytes: 256 << 20, MaxSteps: 100000, MaxOutputBytes: 1 << 16},
	}
	fsCfg, err := capfs.Factory().Validate([]byte(`{}`), deps.Limits)
	if err != nil {
		t.Fatal(err)
	}
	creation := SessionCreation{
		InstanceID:     "ins_test",
		UserID:         "u1",
		UserEmail:      "u1@example.com",
		Capabilities:   map[string]any{"fs": fsCfg},
		MaxSteps:       100000,
		MaxOutputBytes: 1 << 16,
		TestOnly:       true,
	}
	cfg := ProgramConfig{
		Sources: map[string][]byte{
			"helpers.star": []byte(`
def normalize(s):
    return s.upper()
`),
			"handlers.star": []byte(`
def standalone_helper(x):
    return x * 2
`),
			"main.star": []byte(`
def main(inp):
    data = fs.read(inp["path"])
    return {"content": normalize(data)}
`),
		},
		InputSchema:  json.RawMessage(`{"type":"object","properties":{"path":{"type":"string"}},"required":["path"]}`),
		OutputSchema: json.RawMessage(`{"type":"object"}`),
		JSONLimits:   serving.DefaultLimits(),
	}
	prog, prepRes := eng.PrepareProgram(context.Background(), cfg, deps, creation, ProgramCall{ID: "prep-1"})
	assert.Nil(t, prepRes.Error)
	if !assert.NotNil(t, prog) {
		return
	}

	// Passing test case with monkey_patch + assert
	passRes := eng.InvokeProgram(context.Background(), prog, nil, deps, creation, ProgramCall{
		ID: "test-pass",
		TestCode: `
def fake_read(path):
    return "hello " + path

test.monkey_patch(target=fs.read, handler=fake_read)
out = main({"path": "world"})
assert.eq(out["content"], "HELLO WORLD")
assert.eq(normalize("abc"), "ABC")
assert.eq(standalone_helper(21), 42)
print("ok")
`,
	})
	assert.Nil(t, passRes.Error)
	assert.Equal(t, "ok\n", passRes.Stdout)

	// Failing test case returns assertion_failed
	failRes := eng.InvokeProgram(context.Background(), prog, nil, deps, creation, ProgramCall{
		ID: "test-fail",
		TestCode: `
test.monkey_patch(target=fs.read, handler=lambda p: "nope")
out = main({"path": "x"})
assert.eq(out["content"], "EXPECTED")
`,
	})
	if assert.NotNil(t, failRes.Error) {
		assert.Equal(t, "assertion_failed", failRes.Error.Code)
		assert.True(t, strings.Contains(failRes.Error.Message, "expected \"EXPECTED\", got \"NOPE\""), failRes.Error.Message)
	}
}
