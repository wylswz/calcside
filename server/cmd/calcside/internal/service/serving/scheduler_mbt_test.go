package serving

import (
	"context"
	"encoding/json"
	"fmt"
	"os"
	"path/filepath"
	"sync/atomic"
	"testing"
	"time"

	"calcside/cmd/calcside/internal/scheduler"
	"calcside/internal/quintmbt"
	"calcside/internal/runtime"
	"calcside/internal/store"
	"calcside/internal/store/storetest"
	"calcside/internal/types"

	_ "calcside/cmd/calcside/internal/gormstore"
)

// TestSchedulerMBT replays Quint-generated ITF traces from specs/quint/scheduler.qnt
// against the real SQLite store, serving.Service (master), and scheduler.Scheduler.
func TestSchedulerMBT(t *testing.T) {
	dir := os.Getenv("CALCSIDE_QUINT_MBT_DIR")
	if dir == "" {
		dir = "testdata"
	}
	files, err := filepath.Glob(filepath.Join(dir, "scheduler_mbt_*.itf.json"))
	if err != nil {
		t.Fatal(err)
	}
	if len(files) == 0 {
		t.Fatalf("no scheduler_mbt_*.itf.json fixtures found in %s", dir)
	}
	for _, f := range files {
		t.Run(filepath.Base(f), func(t *testing.T) {
			tr, err := quintmbt.LoadTrace(f)
			if err != nil {
				t.Fatalf("LoadTrace: %v", err)
			}
			replaySchedulerTrace(t, tr)
		})
	}
}

func replaySchedulerTrace(t *testing.T, tr *quintmbt.Trace) {
	t.Helper()
	if len(tr.States) == 0 {
		t.Fatal("empty trace")
	}
	ctx := context.Background()
	clk := &fakeNow{}
	clk.t.Store(t0.UnixNano())

	dsn := storetest.SQLite(t)
	st, err := store.Open(ctx, types.DriverSQLite, dsn)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { st.Close() })

	// 1 tick == 1s, matching LEASE_DURATION = 3 and NODE_TTL = 5 in scheduler.qnt.
	sch, err := scheduler.New(scheduler.Options{
		Store:         st,
		Now:           clk.Now,
		LeaseDuration: 3 * time.Second,
		NodeTTL:       5 * time.Second,
	})
	if err != nil {
		t.Fatal(err)
	}
	svc, err := New(Options{
		Store:                st,
		Secrets:              &fakeSecrets{},
		Scheduler:            sch,
		NodeTTL:              5 * time.Second,
		LeaseDuration:        3 * time.Second,
		DisableAutoReconcile: true,
		Now:                  clk.Now,
	})
	if err != nil {
		t.Fatal(err)
	}

	if err := st.CreateWorkspace(ctx, &store.Workspace{ID: "ws_1", Name: "ws_1"}); err != nil {
		t.Fatalf("CreateWorkspace: %v", err)
	}
	u := seedUser(t, st)
	rel1 := makeRelease(t, "rel1", u.ID)
	rel2 := makeRelease(t, "rel2", u.ID)
	releases := map[string]*store.ServingRelease{
		"rel1": rel1,
		"rel2": rel2,
	}

	// Map Quint abstract IDs ("i1", "i2", replica ints) to real store IDs.
	apps := map[string]*store.Application{}
	instIDs := map[string]string{}
	repIDs := map[int64]string{}
	var nodeAddrs atomic.Int64

	addrFor := func(nid string) string {
		_ = nodeAddrs.Add(1)
		switch nid {
		case "n1":
			return "10.0.0.1:8090"
		case "n2":
			return "10.0.0.2:8090"
		case "n3":
			return "10.0.0.3:8090"
		default:
			return fmt.Sprintf("10.0.0.%d:8090", nodeAddrs.Load())
		}
	}

	// Step 0: init
	for _, qiid := range []string{"i1", "i2"} {
		app, err := store.NewApplication("ws_1", u.ID, "app-"+qiid,
			[]store.ApplicationSection{{ID: "main", Code: "def main(i): return {}"}},
			json.RawMessage(`{}`), nil, nil, clk.Now())
		if err != nil {
			t.Fatalf("NewApplication(%s): %v", qiid, err)
		}
		if err := st.CreateApplication(ctx, app); err != nil {
			t.Fatalf("CreateApplication(%s): %v", qiid, err)
		}
		pin, err := st.PublishApplication(ctx, "ws_1", app.ID, app.Version, rel1, clk.Now())
		if err != nil {
			t.Fatalf("PublishApplication(%s): %v", qiid, err)
		}
		app.PublishedVersion = app.Version
		app.PersistentInstanceID = pin.ID
		apps[qiid] = app
		instIDs[qiid] = pin.ID
	}

	assertSchedulerState(t, ctx, st, clk.Now(), tr.States[0], releases, instIDs, repIDs)

	for idx := 1; idx < len(tr.States); idx++ {
		stVal := tr.States[idx]
		act, err := stVal.ActionTaken()
		if err != nil {
			t.Fatalf("state %d ActionTaken: %v", idx, err)
		}
		picks, err := stVal.NondetPicks()
		if err != nil {
			t.Fatalf("state %d NondetPicks: %v", idx, err)
		}

		switch act {
		case "tick":
			clk.Advance(time.Second)

		case "registerNode":
			nid := mustPickString(t, idx, picks, "nid")
			bid := mustPickString(t, idx, picks, "bid")
			capVal := mustPickInt64(t, idx, picks, "cap")
			// Capacity is fixed per boot in nodeagent; reuse the boot's capacity on refresh.
			if prevNode, ok := findQuintNode(tr.States[idx-1], nid); ok && prevNode.bootID == bid {
				capVal = prevNode.capacity
			}
			_, err := svc.RegisterNode(ctx, &runtime.NodeRegisterRequest{
				NodeID:   nid,
				BootID:   bid,
				Addr:     addrFor(nid),
				Capacity: int(capVal),
			})
			if err != nil {
				t.Fatalf("state %d RegisterNode(%s, %s): %v", idx, nid, bid, err)
			}

		case "heartbeatNode":
			nid := mustPickString(t, idx, picks, "nid")
			bid := mustPickString(t, idx, picks, "bid")
			// Read the node's current incarnation and capacity from the Quint pre-state.
			qNode := mustQuintNode(t, tr.States[idx-1], nid)
			ok, err := st.HeartbeatServingNode(ctx, store.ServingNodeFence{
				NodeID: nid, BootID: bid, Incarnation: qNode.incarnation,
			}, clk.Now(), clk.Now().Add(5*time.Second), int(qNode.capacity))
			if err != nil || !ok {
				t.Fatalf("state %d HeartbeatServingNode(%s, %s): ok=%v err=%v", idx, nid, bid, ok, err)
			}

		case "setInstanceEnabled":
			iid := mustPickString(t, idx, picks, "iid")
			en := mustPickBool(t, idx, picks, "en")
			cur, err := st.GetPersistentInstance(ctx, "ws_1", instIDs[iid])
			if err != nil {
				t.Fatalf("state %d GetPersistentInstance(%s): %v", idx, iid, err)
			}
			ok, err := st.SetPersistentEnabled(ctx, "ws_1", instIDs[iid], cur.Generation, en, clk.Now())
			if err != nil || !ok {
				t.Fatalf("state %d SetPersistentEnabled(%s, %v): ok=%v err=%v", idx, iid, en, ok, err)
			}

		case "publishRelease":
			iid := mustPickString(t, idx, picks, "iid")
			relName := mustPickString(t, idx, picks, "rel")
			app := apps[iid]
			app.Name = fmt.Sprintf("app-%s-v%d", iid, app.Version+1)
			app.UpdatedAt = clk.Now()
			ok, err := st.UpdateApplicationDraft(ctx, app, app.Version)
			if err != nil || !ok {
				t.Fatalf("state %d UpdateApplicationDraft(%s): ok=%v err=%v", idx, iid, ok, err)
			}
			app.Version++
			if _, err := st.PublishApplication(ctx, "ws_1", app.ID, app.Version, releases[relName], clk.Now()); err != nil {
				t.Fatalf("state %d PublishApplication(%s, %s): %v", idx, iid, relName, err)
			}

		case "claimReplica":
			iid := mustPickString(t, idx, picks, "iid")
			nid := mustPickString(t, idx, picks, "nid")
			curInst, err := st.GetPersistentInstance(ctx, "ws_1", instIDs[iid])
			if err != nil {
				t.Fatalf("state %d GetPersistentInstance(%s): %v", idx, iid, err)
			}
			liveNodes, err := st.ListServingNodes(ctx, clk.Now())
			if err != nil {
				t.Fatalf("state %d ListServingNodes: %v", idx, err)
			}
			var target *store.ServingNode
			for _, n := range liveNodes {
				if n.NodeID == nid {
					target = n
					break
				}
			}
			if target == nil {
				t.Fatalf("state %d claimReplica: node %s not live in store", idx, nid)
			}
			rep, err := sch.ClaimCandidate(ctx, curInst, target, curInst.LastEpoch, clk.Now())
			if err != nil || rep == nil {
				t.Fatalf("state %d ClaimCandidate(%s, %s): rep=%v err=%v", idx, iid, nid, rep, err)
			}
			qNextRid := mustFieldInt64(t, tr.States[idx-1], "nextReplicaId")
			repIDs[qNextRid] = rep.ID

		case "renewReplica":
			qrid := mustPickInt64(t, idx, picks, "rid")
			realRID := repIDs[qrid]
			row, err := st.GetServingReplica(ctx, realRID)
			if err != nil {
				t.Fatalf("state %d GetServingReplica(%d): %v", idx, qrid, err)
			}
			ok, err := st.RenewServingReplica(ctx, store.ServingReplicaFence{
				ReplicaID: row.ID, InstanceID: row.InstanceID, ReleaseID: row.ReleaseID,
				NodeID: row.NodeID, BootID: row.BootID, NodeIncarnation: row.NodeIncarnation,
				Generation: row.Generation, Epoch: row.Epoch,
			}, clk.Now(), clk.Now().Add(sch.LeaseDuration()))
			if err != nil || !ok {
				t.Fatalf("state %d RenewServingReplica(%d): ok=%v err=%v", idx, qrid, ok, err)
			}

		case "reportReplica":
			qrid := mustPickInt64(t, idx, picks, "rid")
			qst := mustPickVariantTag(t, idx, picks, "st")
			realRID := repIDs[qrid]
			row, err := st.GetServingReplica(ctx, realRID)
			if err != nil {
				t.Fatalf("state %d GetServingReplica(%d): %v", idx, qrid, err)
			}
			var targetState, errCode string
			switch qst {
			case "Ready":
				targetState = store.ServingReplicaReady
			case "Failed":
				targetState = store.ServingReplicaFailed
				errCode = "runtime"
			case "Stopped":
				targetState = store.ServingReplicaStopped
			default:
				t.Fatalf("state %d unexpected report state %q", idx, qst)
			}
			ok, err := st.ReportServingReplica(ctx, store.ServingReplicaFence{
				ReplicaID: row.ID, InstanceID: row.InstanceID, ReleaseID: row.ReleaseID,
				NodeID: row.NodeID, BootID: row.BootID, NodeIncarnation: row.NodeIncarnation,
				Generation: row.Generation, Epoch: row.Epoch,
			}, targetState, errCode, clk.Now())
			if err != nil || !ok {
				t.Fatalf("state %d ReportServingReplica(%d, %s): ok=%v err=%v", idx, qrid, targetState, ok, err)
			}

		default:
			t.Fatalf("state %d unknown mbt::actionTaken %q", idx, act)
		}

		assertSchedulerState(t, ctx, st, clk.Now(), stVal, releases, instIDs, repIDs)
	}
}

func makeRelease(t *testing.T, tag, userID string) *store.ServingRelease {
	t.Helper()
	spec := fmt.Sprintf(`{"capabilities":{"fs":{}},"env":{"REL":%q}}`, tag)
	r, err := store.NewServingRelease("ws_1", userID, json.RawMessage(spec), runtime.PolicyBundle{
		Global: map[string]string{"rel": "package rel"},
	}, runtime.ProgramBundle{
		Sources:      map[string][]byte{"main.star": []byte(`def main(i): return {"rel": "` + tag + `"}`)},
		InputSchema:  json.RawMessage(`{}`),
		OutputSchema: json.RawMessage(`{}`),
	}, t0)
	if err != nil {
		t.Fatal(err)
	}
	return r
}

type quintNode struct {
	bootID         string
	incarnation    int64
	capacity       int64
	heartbeatUntil int64
}

func findQuintNode(st quintmbt.State, nid string) (quintNode, bool) {
	v, ok := st.Field("nodes")
	if !ok {
		return quintNode{}, false
	}
	entries, err := v.AsMap()
	if err != nil {
		return quintNode{}, false
	}
	for _, e := range entries {
		k, _ := e.Key.AsString()
		if k == nid {
			rec, err := e.Value.AsRecord()
			if err != nil {
				return quintNode{}, false
			}
			bid, _ := rec["bootId"].AsString()
			inc, _ := rec["incarnation"].AsInt64()
			capVal, _ := rec["capacity"].AsInt64()
			hb, _ := rec["heartbeatUntil"].AsInt64()
			return quintNode{bootID: bid, incarnation: inc, capacity: capVal, heartbeatUntil: hb}, true
		}
	}
	return quintNode{}, false
}

func mustQuintNode(t *testing.T, st quintmbt.State, nid string) quintNode {
	t.Helper()
	n, ok := findQuintNode(st, nid)
	if !ok {
		t.Fatalf("node %s not found in quint state", nid)
	}
	return n
}

func assertSchedulerState(
	t *testing.T,
	ctx context.Context,
	st store.Store,
	now time.Time,
	qst quintmbt.State,
	releases map[string]*store.ServingRelease,
	instIDs map[string]string,
	repIDs map[int64]string,
) {
	t.Helper()
	qClock := mustFieldInt64(t, qst, "clock")
	wantNow := t0.Add(time.Duration(qClock) * time.Second)
	if !now.Equal(wantNow) {
		t.Fatalf("clock mismatch: got %v, want %v (qClock=%d)", now, wantNow, qClock)
	}

	// 1. Compare live nodes (ListServingNodes returns nodes with HeartbeatUntil > now).
	liveNodes, err := st.ListServingNodes(ctx, now)
	if err != nil {
		t.Fatal(err)
	}
	liveMap := map[string]*store.ServingNode{}
	for _, n := range liveNodes {
		liveMap[n.NodeID] = n
	}
	qNodesVal, _ := qst.Field("nodes")
	qNodes, err := qNodesVal.AsMap()
	if err != nil {
		t.Fatal(err)
	}
	expectedLive := 0
	for _, e := range qNodes {
		nid, _ := e.Key.AsString()
		rec, _ := e.Value.AsRecord()
		bid, _ := rec["bootId"].AsString()
		inc, _ := rec["incarnation"].AsInt64()
		capVal, _ := rec["capacity"].AsInt64()
		hb, _ := rec["heartbeatUntil"].AsInt64()
		if hb <= qClock {
			if got, ok := liveMap[nid]; ok {
				t.Fatalf("node %s expired in quint (hb=%d <= clock=%d) but live in store: %+v", nid, hb, qClock, got)
			}
			continue
		}
		expectedLive++
		got, ok := liveMap[nid]
		if !ok {
			t.Fatalf("node %s live in quint (hb=%d > clock=%d) but missing from store", nid, hb, qClock)
		}
		wantHB := t0.Add(time.Duration(hb) * time.Second)
		if got.BootID != bid || got.Incarnation != inc || int64(got.Capacity) != capVal || !got.HeartbeatUntil.Equal(wantHB) {
			t.Fatalf("node %s mismatch: store=%+v, quint=(boot=%s inc=%d cap=%d hb=%v)", nid, got, bid, inc, capVal, wantHB)
		}
	}
	if len(liveNodes) != expectedLive {
		t.Fatalf("live node count=%d, want %d", len(liveNodes), expectedLive)
	}

	// 2. Compare instances.
	qInstsVal, _ := qst.Field("instances")
	qInsts, err := qInstsVal.AsMap()
	if err != nil {
		t.Fatal(err)
	}
	for _, e := range qInsts {
		qiid, _ := e.Key.AsString()
		rec, _ := e.Value.AsRecord()
		qEn, _ := rec["enabled"].AsBool()
		qRel, _ := rec["releaseId"].AsString()
		qGen, _ := rec["generation"].AsInt64()
		qEpoch, _ := rec["lastEpoch"].AsInt64()
		qActive, _ := rec["activeReplicaId"].AsInt64()
		qFails, _ := rec["consecutiveFailures"].AsInt64()
		qRetry, _ := rec["retryAfter"].AsInt64()

		got, err := st.GetPersistentInstance(ctx, "ws_1", instIDs[qiid])
		if err != nil {
			t.Fatalf("GetPersistentInstance(%s): %v", qiid, err)
		}
		wantActive := ""
		if qActive != 0 {
			wantActive = repIDs[qActive]
		}
		if got.Enabled != qEn || got.ReleaseID != releases[qRel].ID || got.Generation != qGen ||
			got.LastEpoch != qEpoch || got.ActiveReplicaID != wantActive || int64(got.ConsecutiveFailures) != qFails {
			t.Fatalf("instance %s mismatch:\n  store=%+v\n  quint=(en=%v rel=%s gen=%d epoch=%d active=%q fails=%d)",
				qiid, got, qEn, releases[qRel].ID, qGen, qEpoch, wantActive, qFails)
		}
		if qRetry == -1 {
			if got.RetryAfter != nil {
				t.Fatalf("instance %s retryAfter=%v, want nil", qiid, got.RetryAfter)
			}
		} else {
			wantRetry := t0.Add(time.Duration(qRetry) * time.Second)
			if got.RetryAfter == nil || !got.RetryAfter.Equal(wantRetry) {
				t.Fatalf("instance %s retryAfter=%v, want %v", qiid, got.RetryAfter, wantRetry)
			}
		}
	}

	// 3. Compare replicas.
	qRepsVal, _ := qst.Field("replicas")
	qReps, err := qRepsVal.AsMap()
	if err != nil {
		t.Fatal(err)
	}
	for _, e := range qReps {
		qrid, _ := e.Key.AsInt64()
		rec, _ := e.Value.AsRecord()
		qIid, _ := rec["instanceId"].AsString()
		qRel, _ := rec["releaseId"].AsString()
		qNid, _ := rec["nodeId"].AsString()
		qBid, _ := rec["bootId"].AsString()
		qInc, _ := rec["nodeIncarnation"].AsInt64()
		qGen, _ := rec["generation"].AsInt64()
		qEp, _ := rec["epoch"].AsInt64()
		qState, _, _ := rec["state"].AsVariant()
		qLease, _ := rec["leaseUntil"].AsInt64()

		got, err := st.GetServingReplica(ctx, repIDs[qrid])
		if err != nil {
			t.Fatalf("GetServingReplica(%d): %v", qrid, err)
		}
		wantState := map[string]string{
			"Preparing": store.ServingReplicaPreparing,
			"Ready":     store.ServingReplicaReady,
			"Failed":    store.ServingReplicaFailed,
			"Stopped":   store.ServingReplicaStopped,
		}[qState]
		wantLease := t0.Add(time.Duration(qLease) * time.Second)
		if got.InstanceID != instIDs[qIid] || got.ReleaseID != releases[qRel].ID ||
			got.NodeID != qNid || got.BootID != qBid || got.NodeIncarnation != qInc ||
			got.Generation != qGen || got.Epoch != qEp || got.State != wantState ||
			!got.LeaseUntil.Equal(wantLease) {
			t.Fatalf("replica %d mismatch:\n  store=%+v\n  quint=(inst=%s rel=%s node=%s boot=%s inc=%d gen=%d ep=%d state=%s lease=%v)",
				qrid, got, instIDs[qIid], releases[qRel].ID, qNid, qBid, qInc, qGen, qEp, wantState, wantLease)
		}
	}
}

func mustFieldInt64(t *testing.T, st quintmbt.State, name string) int64 {
	t.Helper()
	v, ok := st.Field(name)
	if !ok {
		t.Fatalf("missing field %s", name)
	}
	n, err := v.AsInt64()
	if err != nil {
		t.Fatalf("field %s: %v", name, err)
	}
	return n
}

func mustPickString(t *testing.T, idx int, picks map[string]quintmbt.Value, name string) string {
	t.Helper()
	some, v, err := picks[name].AsOption()
	if err != nil || !some {
		t.Fatalf("state %d pick %s: some=%v err=%v", idx, name, some, err)
	}
	s, err := v.AsString()
	if err != nil {
		t.Fatalf("state %d pick %s string: %v", idx, name, err)
	}
	return s
}

func mustPickInt64(t *testing.T, idx int, picks map[string]quintmbt.Value, name string) int64 {
	t.Helper()
	some, v, err := picks[name].AsOption()
	if err != nil || !some {
		t.Fatalf("state %d pick %s: some=%v err=%v", idx, name, some, err)
	}
	n, err := v.AsInt64()
	if err != nil {
		t.Fatalf("state %d pick %s int64: %v", idx, name, err)
	}
	return n
}

func mustPickBool(t *testing.T, idx int, picks map[string]quintmbt.Value, name string) bool {
	t.Helper()
	some, v, err := picks[name].AsOption()
	if err != nil || !some {
		t.Fatalf("state %d pick %s: some=%v err=%v", idx, name, some, err)
	}
	b, err := v.AsBool()
	if err != nil {
		t.Fatalf("state %d pick %s bool: %v", idx, name, err)
	}
	return b
}

func mustPickVariantTag(t *testing.T, idx int, picks map[string]quintmbt.Value, name string) string {
	t.Helper()
	some, v, err := picks[name].AsOption()
	if err != nil || !some {
		t.Fatalf("state %d pick %s: some=%v err=%v", idx, name, some, err)
	}
	tag, _, err := v.AsVariant()
	if err != nil {
		t.Fatalf("state %d pick %s variant: %v", idx, name, err)
	}
	return tag
}
