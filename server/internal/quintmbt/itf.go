// Package quintmbt parses Informal Trace Format (ITF) JSON traces emitted
// by `quint run --mbt --out-itf=...` so Go tests can replay Quint-generated
// traces against real implementations.
package quintmbt

import (
	"encoding/json"
	"fmt"
	"os"
	"strconv"
)

// Trace is a parsed Quint ITF trace.
type Trace struct {
	Meta   TraceMeta `json:"#meta"`
	Vars   []string  `json:"vars"`
	States []State   `json:"states"`
}

// TraceMeta holds the top-level #meta block of an ITF trace.
type TraceMeta struct {
	Format      string `json:"format"`
	Source      string `json:"source"`
	Status      string `json:"status"`
	Description string `json:"description"`
}

// State is a single state snapshot in an ITF trace.
type State struct {
	Fields map[string]Value
}

// UnmarshalJSON decodes an ITF state object into Fields.
func (s *State) UnmarshalJSON(data []byte) error {
	var raw map[string]json.RawMessage
	if err := json.Unmarshal(data, &raw); err != nil {
		return err
	}
	s.Fields = make(map[string]Value, len(raw))
	for k, v := range raw {
		s.Fields[k] = Value{raw: v}
	}
	return nil
}

// Field returns the named state variable.
func (s State) Field(name string) (Value, bool) {
	v, ok := s.Fields[name]
	return v, ok
}

// ActionTaken returns the Quint MBT `mbt::actionTaken` string, or "" if absent.
func (s State) ActionTaken() (string, error) {
	v, ok := s.Fields["mbt::actionTaken"]
	if !ok {
		return "", nil
	}
	return v.AsString()
}

// NondetPicks returns the Quint MBT `mbt::nondetPicks` record, or nil if absent.
func (s State) NondetPicks() (map[string]Value, error) {
	v, ok := s.Fields["mbt::nondetPicks"]
	if !ok {
		return nil, nil
	}
	return v.AsRecord()
}

// LoadTrace reads and parses an ITF JSON file from disk.
func LoadTrace(path string) (*Trace, error) {
	data, err := os.ReadFile(path)
	if err != nil {
		return nil, err
	}
	return ParseTrace(data)
}

// ParseTrace parses an ITF JSON payload.
func ParseTrace(data []byte) (*Trace, error) {
	var tr Trace
	if err := json.Unmarshal(data, &tr); err != nil {
		return nil, fmt.Errorf("quintmbt: parse trace: %w", err)
	}
	return &tr, nil
}

// Value wraps a raw JSON-encoded ITF value.
type Value struct {
	raw json.RawMessage
}

// MapEntry is a single key-value pair from an ITF #map.
type MapEntry struct {
	Key   Value
	Value Value
}

// AsBool decodes a JSON boolean.
func (v Value) AsBool() (bool, error) {
	var b bool
	if err := json.Unmarshal(v.raw, &b); err != nil {
		return false, fmt.Errorf("quintmbt: expected bool: %w", err)
	}
	return b, nil
}

// AsString decodes a JSON string.
func (v Value) AsString() (string, error) {
	var s string
	if err := json.Unmarshal(v.raw, &s); err != nil {
		return "", fmt.Errorf("quintmbt: expected string: %w", err)
	}
	return s, nil
}

// AsInt64 decodes an ITF #bigint (`{"#bigint": "42"}`) or plain JSON integer.
func (v Value) AsInt64() (int64, error) {
	var obj struct {
		BigInt *string `json:"#bigint"`
	}
	if err := json.Unmarshal(v.raw, &obj); err == nil && obj.BigInt != nil {
		n, err := strconv.ParseInt(*obj.BigInt, 10, 64)
		if err != nil {
			return 0, fmt.Errorf("quintmbt: invalid #bigint %q: %w", *obj.BigInt, err)
		}
		return n, nil
	}
	var n int64
	if err := json.Unmarshal(v.raw, &n); err != nil {
		return 0, fmt.Errorf("quintmbt: expected int64: %w", err)
	}
	return n, nil
}

// AsVariant decodes a tagged sum type (`{"tag": "...", "value": ...}`).
func (v Value) AsVariant() (string, Value, error) {
	var obj struct {
		Tag   *string         `json:"tag"`
		Value json.RawMessage `json:"value"`
	}
	if err := json.Unmarshal(v.raw, &obj); err != nil {
		return "", Value{}, fmt.Errorf("quintmbt: expected variant: %w", err)
	}
	if obj.Tag == nil {
		return "", Value{}, fmt.Errorf("quintmbt: missing variant tag in %s", string(v.raw))
	}
	return *obj.Tag, Value{raw: obj.Value}, nil
}

// AsOption decodes a Quint Option (`Some(x)` / `None`).
func (v Value) AsOption() (bool, Value, error) {
	tag, val, err := v.AsVariant()
	if err != nil {
		return false, Value{}, err
	}
	switch tag {
	case "Some":
		return true, val, nil
	case "None":
		return false, Value{}, nil
	default:
		return false, Value{}, fmt.Errorf("quintmbt: unexpected Option tag %q", tag)
	}
}

// AsRecord decodes a JSON object / Quint record into named fields.
func (v Value) AsRecord() (map[string]Value, error) {
	var raw map[string]json.RawMessage
	if err := json.Unmarshal(v.raw, &raw); err != nil {
		return nil, fmt.Errorf("quintmbt: expected record: %w", err)
	}
	out := make(map[string]Value, len(raw))
	for k, val := range raw {
		out[k] = Value{raw: val}
	}
	return out, nil
}

// AsSet decodes an ITF #set (`{"#set": [...]}`).
func (v Value) AsSet() ([]Value, error) {
	var obj struct {
		Set []json.RawMessage `json:"#set"`
	}
	if err := json.Unmarshal(v.raw, &obj); err != nil {
		return nil, fmt.Errorf("quintmbt: expected #set: %w", err)
	}
	out := make([]Value, len(obj.Set))
	for i, item := range obj.Set {
		out[i] = Value{raw: item}
	}
	return out, nil
}

// AsTuple decodes an ITF #tup (`{"#tup": [...]}`).
func (v Value) AsTuple() ([]Value, error) {
	var obj struct {
		Tup []json.RawMessage `json:"#tup"`
	}
	if err := json.Unmarshal(v.raw, &obj); err != nil {
		return nil, fmt.Errorf("quintmbt: expected #tup: %w", err)
	}
	out := make([]Value, len(obj.Tup))
	for i, item := range obj.Tup {
		out[i] = Value{raw: item}
	}
	return out, nil
}

// AsList decodes a JSON array / Quint list.
func (v Value) AsList() ([]Value, error) {
	var items []json.RawMessage
	if err := json.Unmarshal(v.raw, &items); err != nil {
		return nil, fmt.Errorf("quintmbt: expected list: %w", err)
	}
	out := make([]Value, len(items))
	for i, item := range items {
		out[i] = Value{raw: item}
	}
	return out, nil
}

// AsMap decodes an ITF #map (`{"#map": [[k, v], ...]}`).
func (v Value) AsMap() ([]MapEntry, error) {
	var obj struct {
		Map [][2]json.RawMessage `json:"#map"`
	}
	if err := json.Unmarshal(v.raw, &obj); err != nil {
		return nil, fmt.Errorf("quintmbt: expected #map: %w", err)
	}
	out := make([]MapEntry, len(obj.Map))
	for i, pair := range obj.Map {
		out[i] = MapEntry{
			Key:   Value{raw: pair[0]},
			Value: Value{raw: pair[1]},
		}
	}
	return out, nil
}
