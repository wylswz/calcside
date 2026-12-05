package stdlib

import (
	"context"
	"errors"
	"strings"
	"testing"

	"calcside/internal/capability"
	"go.starlark.net/starlark"
)

func evalAssert(t *testing.T, code string) (starlark.StringDict, error) {
	t.Helper()
	th := &starlark.Thread{Name: "assert-test"}
	th.SetLocal(capability.ContextKey, context.Background())
	return starlark.ExecFile(th, "test.star", code, Modules())
}

func TestAssertModulePass(t *testing.T) {
	code := `
assert.true(True)
assert.true(1, "non-zero is truthy")
assert.false(False)
assert.false([], "empty list is falsy")
assert.eq({"a": 1, "b": [2, 3]}, {"b": [2, 3], "a": 1})
assert.ne(1, 2)
assert.contains("hello world", "world")
assert.contains([1, 2, 3], 2)
assert.contains({"k": 1}, "k")
assert.len([1, 2, 3], 3)
assert.len("abc", 3)
err_msg = assert.raises(lambda: 1 // 0, contains="division by zero")
assert.contains(err_msg, "division by zero")
`
	if _, err := evalAssert(t, code); err != nil {
		t.Fatalf("expected all assertions to pass, got %v", err)
	}
}

func TestAssertModuleFailures(t *testing.T) {
	cases := []struct {
		name string
		code string
		want string
	}{
		{"true", `assert.true(False, "bad flag")`, "bad flag"},
		{"false", `assert.false(True)`, "expected falsy value"},
		{"eq", `assert.eq(1, 2, "mismatch")`, "mismatch: expected 2, got 1"},
		{"ne", `assert.ne(5, 5)`, "expected value not equal to 5"},
		{"contains", `assert.contains([1, 2], 3)`, "3 not found in [1, 2]"},
		{"len", `assert.len("ab", 3)`, "expected len 3, got 2"},
		{"raises_none", `assert.raises(lambda: 42)`, "expected function to raise an error"},
		{"raises_mismatch", `assert.raises(lambda: 1 // 0, contains="nope")`, `expected error containing "nope"`},
		{"fail", `assert.fail("boom")`, "boom"},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			_, err := evalAssert(t, tc.code)
			if err == nil {
				t.Fatalf("expected assertion error, got nil")
			}
			if !errors.Is(err, ErrAssertionFailed) {
				t.Fatalf("expected ErrAssertionFailed, got %T: %v", err, err)
			}
			if !strings.Contains(err.Error(), tc.want) {
				t.Fatalf("expected error containing %q, got %q", tc.want, err.Error())
			}
		})
	}
}
