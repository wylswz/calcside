package stdlib

import (
	"errors"
	"fmt"
	"strings"

	"go.starlark.net/starlark"
	"go.starlark.net/syntax"
)

// ErrAssertionFailed is returned by assert.* helpers when an assertion fails.
var ErrAssertionFailed = errors.New("assertion failed")

const maxAssertReprBytes = 256

func assertFailErr(detail string, msg string) error {
	if msg != "" {
		return fmt.Errorf("%w: %s: %s", ErrAssertionFailed, msg, detail)
	}
	return fmt.Errorf("%w: %s", ErrAssertionFailed, detail)
}

func boundedRepr(v starlark.Value) string {
	if v == nil {
		return "<nil>"
	}
	s := v.String()
	if len(s) <= maxAssertReprBytes {
		return s
	}
	return s[:maxAssertReprBytes] + "...(truncated)"
}

func assertTrue(_ *starlark.Thread, b *starlark.Builtin, args starlark.Tuple, kwargs []starlark.Tuple) (starlark.Value, error) {
	var cond starlark.Value
	var msg string
	if err := unpack(b, args, kwargs, "cond", &cond, "msg?", &msg); err != nil {
		return nil, err
	}
	if cond.Truth() == starlark.False {
		return nil, assertFailErr(fmt.Sprintf("expected truthy value, got %s", boundedRepr(cond)), msg)
	}
	return starlark.None, nil
}

func assertFalse(_ *starlark.Thread, b *starlark.Builtin, args starlark.Tuple, kwargs []starlark.Tuple) (starlark.Value, error) {
	var cond starlark.Value
	var msg string
	if err := unpack(b, args, kwargs, "cond", &cond, "msg?", &msg); err != nil {
		return nil, err
	}
	if cond.Truth() == starlark.True {
		return nil, assertFailErr(fmt.Sprintf("expected falsy value, got %s", boundedRepr(cond)), msg)
	}
	return starlark.None, nil
}

func assertEq(_ *starlark.Thread, b *starlark.Builtin, args starlark.Tuple, kwargs []starlark.Tuple) (starlark.Value, error) {
	var actual, expected starlark.Value
	var msg string
	if err := unpack(b, args, kwargs, "actual", &actual, "expected", &expected, "msg?", &msg); err != nil {
		return nil, err
	}
	eq, err := starlark.Equal(actual, expected)
	if err != nil {
		return nil, fmt.Errorf("comparison failed: %w", err)
	}
	if !eq {
		return nil, assertFailErr(fmt.Sprintf("expected %s, got %s", boundedRepr(expected), boundedRepr(actual)), msg)
	}
	return starlark.None, nil
}

func assertNe(_ *starlark.Thread, b *starlark.Builtin, args starlark.Tuple, kwargs []starlark.Tuple) (starlark.Value, error) {
	var actual, unexpected starlark.Value
	var msg string
	if err := unpack(b, args, kwargs, "actual", &actual, "unexpected", &unexpected, "msg?", &msg); err != nil {
		return nil, err
	}
	eq, err := starlark.Equal(actual, unexpected)
	if err != nil {
		return nil, fmt.Errorf("comparison failed: %w", err)
	}
	if eq {
		return nil, assertFailErr(fmt.Sprintf("expected value not equal to %s", boundedRepr(unexpected)), msg)
	}
	return starlark.None, nil
}

func assertContains(_ *starlark.Thread, b *starlark.Builtin, args starlark.Tuple, kwargs []starlark.Tuple) (starlark.Value, error) {
	var container, item starlark.Value
	var msg string
	if err := unpack(b, args, kwargs, "container", &container, "item", &item, "msg?", &msg); err != nil {
		return nil, err
	}
	res, err := starlark.Binary(syntax.IN, item, container)
	if err != nil {
		return nil, fmt.Errorf("containment check failed: %w", err)
	}
	if res != starlark.True {
		return nil, assertFailErr(fmt.Sprintf("%s not found in %s", boundedRepr(item), boundedRepr(container)), msg)
	}
	return starlark.None, nil
}

func assertLen(_ *starlark.Thread, b *starlark.Builtin, args starlark.Tuple, kwargs []starlark.Tuple) (starlark.Value, error) {
	var container starlark.Value
	var expected int
	var msg string
	if err := unpack(b, args, kwargs, "container", &container, "expected", &expected, "msg?", &msg); err != nil {
		return nil, err
	}
	n := starlark.Len(container)
	if n < 0 {
		return nil, fmt.Errorf("value of type %s has no len", container.Type())
	}
	if n != expected {
		return nil, assertFailErr(fmt.Sprintf("expected len %d, got %d", expected, n), msg)
	}
	return starlark.None, nil
}

func assertRaises(t *starlark.Thread, b *starlark.Builtin, args starlark.Tuple, kwargs []starlark.Tuple) (starlark.Value, error) {
	var fnVal starlark.Value
	var contains string
	var msg string
	if err := unpack(b, args, kwargs, "fn", &fnVal, "contains?", &contains, "msg?", &msg); err != nil {
		return nil, err
	}
	fn, ok := fnVal.(starlark.Callable)
	if !ok {
		return nil, errors.New("expected a callable fn")
	}
	_, err := starlark.Call(t, fn, nil, nil)
	if cerr := checkpoint(t); cerr != nil {
		return nil, cerr
	}
	if err == nil {
		return nil, assertFailErr("expected function to raise an error, but it succeeded", msg)
	}
	if contains != "" && !strings.Contains(err.Error(), contains) {
		return nil, assertFailErr(fmt.Sprintf("expected error containing %q, got %q", contains, err.Error()), msg)
	}
	return starlark.String(err.Error()), nil
}

func assertFail(_ *starlark.Thread, b *starlark.Builtin, args starlark.Tuple, kwargs []starlark.Tuple) (starlark.Value, error) {
	var msg string
	if err := unpack(b, args, kwargs, "msg?", &msg); err != nil {
		return nil, err
	}
	if msg == "" {
		msg = "assertion failed"
	}
	return nil, fmt.Errorf("%w: %s", ErrAssertionFailed, msg)
}
