package ext

import (
	"sort"
	"strings"

	"go.starlark.net/starlark"
)

func starlarkParamJSONType(t string) string {
	switch strings.ToLower(strings.TrimSpace(t)) {
	case "int", "integer":
		return "integer"
	case "float", "number":
		return "number"
	case "bool", "boolean":
		return "boolean"
	case "list", "array", "string_list":
		return "array"
	case "dict", "object", "map":
		return "object"
	default:
		return "string"
	}
}

// buildExtensionToolSchemas builds a frozen Starlark dict mapping each
// non-LLM extension alias to its list of normalized LLM tool definitions
// derived from capability.yaml ops and parameter metadata.
func buildExtensionToolSchemas(v validated) starlark.Value {
	aliases := make([]string, 0, len(v))
	for a, ac := range v {
		if !ac.llmExt {
			aliases = append(aliases, a)
		}
	}
	sort.Strings(aliases)
	out := starlark.NewDict(len(aliases))
	for _, alias := range aliases {
		ac := v[alias]
		tools := make([]starlark.Value, 0, len(ac.mod.Manifest.Ops))
		for _, op := range ac.mod.Manifest.Ops {
			props := starlark.NewDict(len(op.Params))
			var req []starlark.Value
			docByName := map[string]int{}
			for i, pd := range op.ParamDocs {
				docByName[pd.Name] = i
			}
			for _, pname := range op.Params {
				pobj := starlark.NewDict(2)
				jtype := "string"
				optional := false
				if idx, ok := docByName[pname]; ok {
					pd := op.ParamDocs[idx]
					jtype = starlarkParamJSONType(pd.Type)
					optional = pd.Optional
					if pd.Doc != "" {
						_ = pobj.SetKey(starlark.String("description"), starlark.String(pd.Doc))
					}
				}
				_ = pobj.SetKey(starlark.String("type"), starlark.String(jtype))
				_ = props.SetKey(starlark.String(pname), pobj)
				if !optional {
					req = append(req, starlark.String(pname))
				}
			}
			params := starlark.NewDict(3)
			_ = params.SetKey(starlark.String("type"), starlark.String("object"))
			_ = params.SetKey(starlark.String("properties"), props)
			if len(req) > 0 {
				_ = params.SetKey(starlark.String("required"), starlark.NewList(req))
			}
			td := starlark.NewDict(5)
			_ = td.SetKey(starlark.String("name"), starlark.String(alias+"__"+op.Name))
			_ = td.SetKey(starlark.String("alias"), starlark.String(alias))
			_ = td.SetKey(starlark.String("op"), starlark.String(op.Name))
			_ = td.SetKey(starlark.String("description"), starlark.String(op.Doc))
			_ = td.SetKey(starlark.String("parameters"), params)
			tools = append(tools, td)
		}
		_ = out.SetKey(starlark.String(alias), starlark.NewList(tools))
	}
	out.Freeze()
	return out
}

// extractLLMAuditMeta copies non-sensitive LLM response metadata into
// audit meta (finish_reason, token usage, tool call count and names).
// Prompts, completions, and tool call arguments are never recorded.
func extractLLMAuditMeta(v starlark.Value, meta map[string]any) {
	d, ok := v.(*starlark.Dict)
	if !ok {
		return
	}
	if fv, found, _ := d.Get(starlark.String("finish_reason")); found {
		if fs, ok := fv.(starlark.String); ok && string(fs) != "" {
			meta["finish_reason"] = string(fs)
		}
	}
	if uv, found, _ := d.Get(starlark.String("usage")); found {
		if ud, ok := uv.(*starlark.Dict); ok {
			if iv, ok2, _ := ud.Get(starlark.String("input_tokens")); ok2 {
				if si, ok3 := iv.(starlark.Int); ok3 {
					if n, ok4 := si.Int64(); ok4 {
						meta["input_tokens"] = n
					}
				}
			}
			if ov, ok2, _ := ud.Get(starlark.String("output_tokens")); ok2 {
				if si, ok3 := ov.(starlark.Int); ok3 {
					if n, ok4 := si.Int64(); ok4 {
						meta["output_tokens"] = n
					}
				}
			}
		}
	}
	if tcv, found, _ := d.Get(starlark.String("tool_calls")); found {
		if tcl, ok := tcv.(*starlark.List); ok {
			meta["tool_calls_count"] = tcl.Len()
			if tcl.Len() > 0 {
				names := make([]string, 0, tcl.Len())
				for i := 0; i < tcl.Len(); i++ {
					if td, ok := tcl.Index(i).(*starlark.Dict); ok {
						if nv, ok2, _ := td.Get(starlark.String("name")); ok2 {
							if ns, ok3 := nv.(starlark.String); ok3 && string(ns) != "" {
								names = append(names, string(ns))
							}
						}
					}
				}
				if len(names) > 0 {
					meta["tool_names"] = names
				}
			}
		}
	}
}
