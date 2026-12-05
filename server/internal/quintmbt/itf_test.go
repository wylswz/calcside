package quintmbt

import "testing"

func TestParseTraceAndValues(t *testing.T) {
	raw := []byte(`{
		"#meta": {"format": "ITF", "source": "specs/quint/scheduler.qnt", "status": "ok"},
		"vars": ["clock", "mbt::actionTaken", "mbt::nondetPicks"],
		"states": [{
			"#meta": {"index": 0},
			"clock": {"#bigint": "3"},
			"mbt::actionTaken": "registerNode",
			"mbt::nondetPicks": {
				"nid": {"tag": "Some", "value": "n2"},
				"cap": {"tag": "Some", "value": {"#bigint": "2"}},
				"iid": {"tag": "None", "value": {"#tup": []}}
			},
			"bootHistory": {"#set": [{"#tup": ["n2", "b1"]}]},
			"nodes": {"#map": [["n2", {"bootId": "b1", "capacity": {"#bigint": "2"}}]]},
			"state": {"tag": "Preparing", "value": {"#tup": []}}
		}]
	}`)

	tr, err := ParseTrace(raw)
	if err != nil {
		t.Fatalf("ParseTrace: %v", err)
	}
	if len(tr.States) != 1 {
		t.Fatalf("states len = %d, want 1", len(tr.States))
	}
	st := tr.States[0]
	act, err := st.ActionTaken()
	if err != nil || act != "registerNode" {
		t.Fatalf("ActionTaken = (%q, %v), want registerNode", act, err)
	}
	clk, ok := st.Field("clock")
	if !ok {
		t.Fatal("missing clock")
	}
	if n, err := clk.AsInt64(); err != nil || n != 3 {
		t.Fatalf("clock = (%d, %v), want 3", n, err)
	}
	picks, err := st.NondetPicks()
	if err != nil {
		t.Fatalf("NondetPicks: %v", err)
	}
	some, val, err := picks["nid"].AsOption()
	if err != nil || !some {
		t.Fatalf("nid = (%v, %v), want Some", some, err)
	}
	if s, err := val.AsString(); err != nil || s != "n2" {
		t.Fatalf("nid value = (%q, %v), want n2", s, err)
	}
	some, _, err = picks["iid"].AsOption()
	if err != nil || some {
		t.Fatalf("iid = (%v, %v), want None", some, err)
	}
	bh, _ := st.Field("bootHistory")
	setVals, err := bh.AsSet()
	if err != nil || len(setVals) != 1 {
		t.Fatalf("bootHistory = (%d, %v), want 1", len(setVals), err)
	}
	tup, err := setVals[0].AsTuple()
	if err != nil || len(tup) != 2 {
		t.Fatalf("tuple = (%d, %v), want 2", len(tup), err)
	}
	nodes, _ := st.Field("nodes")
	entries, err := nodes.AsMap()
	if err != nil || len(entries) != 1 {
		t.Fatalf("nodes = (%d, %v), want 1", len(entries), err)
	}
	rec, err := entries[0].Value.AsRecord()
	if err != nil {
		t.Fatalf("node record: %v", err)
	}
	if capVal, err := rec["capacity"].AsInt64(); err != nil || capVal != 2 {
		t.Fatalf("capacity = (%d, %v), want 2", capVal, err)
	}
	repSt, _ := st.Field("state")
	if tag, _, err := repSt.AsVariant(); err != nil || tag != "Preparing" {
		t.Fatalf("state tag = (%q, %v), want Preparing", tag, err)
	}
}
