package quintmbt

import "testing"

// MustFieldInt64 extracts a required int64 field from a Quint ITF state.
func MustFieldInt64(t *testing.T, st State, name string) int64 {
	t.Helper()
	v, ok := st.Field(name)
	if !ok {
		t.Fatalf("quintmbt: missing field %q", name)
	}
	n, err := v.AsInt64()
	if err != nil {
		t.Fatalf("quintmbt: field %q int64: %v", name, err)
	}
	return n
}

// MustFieldBool extracts a required bool field from a Quint ITF state.
func MustFieldBool(t *testing.T, st State, name string) bool {
	t.Helper()
	v, ok := st.Field(name)
	if !ok {
		t.Fatalf("quintmbt: missing field %q", name)
	}
	b, err := v.AsBool()
	if err != nil {
		t.Fatalf("quintmbt: field %q bool: %v", name, err)
	}
	return b
}

// MustFieldString extracts a required string field from a Quint ITF state.
func MustFieldString(t *testing.T, st State, name string) string {
	t.Helper()
	v, ok := st.Field(name)
	if !ok {
		t.Fatalf("quintmbt: missing field %q", name)
	}
	s, err := v.AsString()
	if err != nil {
		t.Fatalf("quintmbt: field %q string: %v", name, err)
	}
	return s
}

// MustFieldVariantTag extracts a required sum-type tag from a Quint ITF state.
func MustFieldVariantTag(t *testing.T, st State, name string) string {
	t.Helper()
	v, ok := st.Field(name)
	if !ok {
		t.Fatalf("quintmbt: missing field %q", name)
	}
	tag, _, err := v.AsVariant()
	if err != nil {
		t.Fatalf("quintmbt: field %q variant: %v", name, err)
	}
	return tag
}

// MustPickString extracts a required Some(string) pick from mbt::nondetPicks.
func MustPickString(t *testing.T, idx int, picks map[string]Value, name string) string {
	t.Helper()
	some, v, err := picks[name].AsOption()
	if err != nil || !some {
		t.Fatalf("state %d pick %q: some=%v err=%v", idx, name, some, err)
	}
	s, err := v.AsString()
	if err != nil {
		t.Fatalf("state %d pick %q string: %v", idx, name, err)
	}
	return s
}

// MustPickInt64 extracts a required Some(int64) pick from mbt::nondetPicks.
func MustPickInt64(t *testing.T, idx int, picks map[string]Value, name string) int64 {
	t.Helper()
	some, v, err := picks[name].AsOption()
	if err != nil || !some {
		t.Fatalf("state %d pick %q: some=%v err=%v", idx, name, some, err)
	}
	n, err := v.AsInt64()
	if err != nil {
		t.Fatalf("state %d pick %q int64: %v", idx, name, err)
	}
	return n
}

// MustPickBool extracts a required Some(bool) pick from mbt::nondetPicks.
func MustPickBool(t *testing.T, idx int, picks map[string]Value, name string) bool {
	t.Helper()
	some, v, err := picks[name].AsOption()
	if err != nil || !some {
		t.Fatalf("state %d pick %q: some=%v err=%v", idx, name, some, err)
	}
	b, err := v.AsBool()
	if err != nil {
		t.Fatalf("state %d pick %q bool: %v", idx, name, err)
	}
	return b
}

// MustPickVariantTag extracts a required Some(variant) tag from mbt::nondetPicks.
func MustPickVariantTag(t *testing.T, idx int, picks map[string]Value, name string) string {
	t.Helper()
	some, v, err := picks[name].AsOption()
	if err != nil || !some {
		t.Fatalf("state %d pick %q: some=%v err=%v", idx, name, some, err)
	}
	tag, _, err := v.AsVariant()
	if err != nil {
		t.Fatalf("state %d pick %q variant: %v", idx, name, err)
	}
	return tag
}
