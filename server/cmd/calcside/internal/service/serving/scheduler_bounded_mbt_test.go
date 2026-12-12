package serving

import (
	"fmt"
	"os"
	"path/filepath"
	"sort"
	"testing"
	"time"

	"calcside/internal/quintmbt"
)

// TestSchedulerBoundedMBT replays Quint-generated ITF traces from the updated
// specs/quint/scheduler.qnt (bounded per-application replicas, draining workers,
// capacity scaling, and batched lease renewal) against the deterministic
// BoundedSchedulerDriver harness scaffolding.
//
// As Phase 7 adds target_replicas, draining, and batched renewal to gormstore
// and scheduler, swap newBoundedSchedulerScaffold for the real SQLite/Postgres
// store-backed driver without changing the trace-replay assertions.
func TestSchedulerBoundedMBT(t *testing.T) {
	dir := os.Getenv("CALCSIDE_QUINT_BOUNDED_SCHEDULER_MBT_DIR")
	if dir == "" {
		dir = "testdata"
	}
	files, err := filepath.Glob(filepath.Join(dir, "scheduler_bounded_mbt_*.itf.json"))
	if err != nil {
		t.Fatal(err)
	}
	if len(files) == 0 {
		t.Fatalf("no scheduler_bounded_mbt_*.itf.json fixtures found in %s", dir)
	}
	for _, f := range files {
		t.Run(filepath.Base(f), func(t *testing.T) {
			tr, err := quintmbt.LoadTrace(f)
			if err != nil {
				t.Fatalf("LoadTrace: %v", err)
			}
			replayBoundedSchedulerTrace(t, tr)
		})
	}
}

type boundedNodeState struct {
	nodeID         string
	bootID         string
	incarnation    int64
	capacity       int64
	heartbeatUntil time.Time
	draining       bool
}

type boundedInstanceState struct {
	id                  string
	enabled             bool
	releaseID           string
	generation          int64
	lastEpoch           int64
	targetReplicas      int64
	activeReplicaID     string
	consecutiveFailures int64
	retryAfter          *time.Time
}

type boundedReplicaState struct {
	id              string
	instanceID      string
	releaseID       string
	nodeID          string
	bootID          string
	nodeIncarnation int64
	generation      int64
	epoch           int64
	state           string
	leaseUntil      time.Time
	retiring        bool
}

// boundedSchedulerDriver is the deterministic MBT contract for Phase 7's
// bounded-placement scheduler and store primitives.
type boundedSchedulerDriver interface {
	RegisterNode(nid, bid string, cap int64) error
	HeartbeatNode(nid, bid string, inc int64) error
	DrainNode(nid string) error
	SetReplicaTarget(iid string, target int64) error
	SetInstanceEnabled(iid string, enabled bool) error
	PublishRelease(iid, rel string) error
	ClaimReplica(iid, nid string) (string, error)
	ReconcileBounded(iid string) (claimedRID string, retired bool, err error)
	RenewReplica(rid string) error
	RenewReplicaBatch(rids []string) error
	ReportReplica(rid, state string) error
	Node(nid string) (boundedNodeState, bool)
	Instance(iid string) (boundedInstanceState, bool)
	Replica(rid string) (boundedReplicaState, bool)
}

// boundedSchedulerScaffold is the in-memory deterministic reference adapter
// implementing boundedSchedulerDriver before Phase 7 schema/store changes land.
type boundedSchedulerScaffold struct {
	clk           *quintmbt.FakeClock
	leaseDuration time.Duration
	nodeTTL       time.Duration
	baseBackoff   time.Duration
	maxBackoff    time.Duration
	nodes         map[string]boundedNodeState
	bootHistory   map[string]bool
	instances     map[string]boundedInstanceState
	replicas      map[string]boundedReplicaState
	nextSeq       int64
}

func newBoundedSchedulerScaffold(clk *quintmbt.FakeClock, iids []string) *boundedSchedulerScaffold {
	s := &boundedSchedulerScaffold{
		clk:           clk,
		leaseDuration: 3 * time.Second,
		nodeTTL:       5 * time.Second,
		baseBackoff:   5 * time.Second,
		maxBackoff:    300 * time.Second,
		nodes:         make(map[string]boundedNodeState),
		bootHistory:   make(map[string]bool),
		instances:     make(map[string]boundedInstanceState),
		replicas:      make(map[string]boundedReplicaState),
	}
	for _, iid := range iids {
		s.instances[iid] = boundedInstanceState{
			id:             iid,
			enabled:        true,
			releaseID:      "rel1",
			generation:     1,
			targetReplicas: 1,
		}
	}
	return s
}

func (s *boundedSchedulerScaffold) isLiveReplica(r boundedReplicaState, now time.Time) bool {
	return (r.state == "Preparing" || r.state == "Ready") && r.leaseUntil.After(now)
}

func (s *boundedSchedulerScaffold) isActiveDesired(r boundedReplicaState, now time.Time) bool {
	return s.isLiveReplica(r, now) && !r.retiring
}

func (s *boundedSchedulerScaffold) liveCountOnBoot(nid, bid string, inc int64, now time.Time) int64 {
	var c int64
	for _, r := range s.replicas {
		if r.nodeID == nid && r.bootID == bid && r.nodeIncarnation == inc && s.isLiveReplica(r, now) {
			c++
		}
	}
	return c
}

func (s *boundedSchedulerScaffold) liveCountForInst(iid string, now time.Time) int64 {
	var c int64
	for _, r := range s.replicas {
		if r.instanceID == iid && s.isLiveReplica(r, now) {
			c++
		}
	}
	return c
}

func (s *boundedSchedulerScaffold) activeCountForInst(iid string, now time.Time) int64 {
	var c int64
	for _, r := range s.replicas {
		if r.instanceID == iid && s.isActiveDesired(r, now) {
			c++
		}
	}
	return c
}

func (s *boundedSchedulerScaffold) nodeBlocked(iid, nid string, now time.Time) bool {
	for _, r := range s.replicas {
		if r.instanceID == iid && r.nodeID == nid && s.isLiveReplica(r, now) {
			return true
		}
	}
	return false
}

func (s *boundedSchedulerScaffold) RegisterNode(nid, bid string, capVal int64) error {
	now := s.clk.Now()
	newHb := now.Add(s.nodeTTL)
	if cur, ok := s.nodes[nid]; ok {
		if cur.bootID == bid {
			if cur.draining {
				return fmt.Errorf("node %s is draining", nid)
			}
			if newHb.After(cur.heartbeatUntil) {
				cur.heartbeatUntil = newHb
			}
			s.nodes[nid] = cur
			return nil
		}
		if s.bootHistory[nid+"\x00"+bid] {
			return fmt.Errorf("historical boot %s for %s", bid, nid)
		}
		cur.bootID = bid
		cur.incarnation++
		cur.capacity = capVal
		cur.heartbeatUntil = newHb
		cur.draining = false
		s.nodes[nid] = cur
		s.bootHistory[nid+"\x00"+bid] = true
		return nil
	}
	s.nodes[nid] = boundedNodeState{
		nodeID:         nid,
		bootID:         bid,
		incarnation:    1,
		capacity:       capVal,
		heartbeatUntil: newHb,
	}
	s.bootHistory[nid+"\x00"+bid] = true
	return nil
}

func (s *boundedSchedulerScaffold) HeartbeatNode(nid, bid string, inc int64) error {
	cur, ok := s.nodes[nid]
	if !ok || cur.bootID != bid || cur.incarnation != inc || cur.draining {
		return fmt.Errorf("heartbeat rejected for %s", nid)
	}
	newHb := s.clk.Now().Add(s.nodeTTL)
	if newHb.After(cur.heartbeatUntil) {
		cur.heartbeatUntil = newHb
	}
	s.nodes[nid] = cur
	return nil
}

func (s *boundedSchedulerScaffold) DrainNode(nid string) error {
	cur, ok := s.nodes[nid]
	if !ok || !cur.heartbeatUntil.After(s.clk.Now()) || cur.draining {
		return fmt.Errorf("drain rejected for %s", nid)
	}
	cur.draining = true
	s.nodes[nid] = cur
	return nil
}

func (s *boundedSchedulerScaffold) SetReplicaTarget(iid string, target int64) error {
	inst, ok := s.instances[iid]
	if !ok || inst.targetReplicas == target {
		return fmt.Errorf("setReplicaTarget rejected for %s", iid)
	}
	inst.targetReplicas = target
	s.instances[iid] = inst
	return nil
}

func (s *boundedSchedulerScaffold) SetInstanceEnabled(iid string, en bool) error {
	inst, ok := s.instances[iid]
	if !ok || inst.enabled == en {
		return fmt.Errorf("setInstanceEnabled rejected for %s", iid)
	}
	inst.enabled = en
	inst.generation++
	inst.activeReplicaID = ""
	inst.consecutiveFailures = 0
	inst.retryAfter = nil
	s.instances[iid] = inst
	return nil
}

func (s *boundedSchedulerScaffold) PublishRelease(iid, rel string) error {
	inst, ok := s.instances[iid]
	if !ok || inst.releaseID == rel {
		return fmt.Errorf("publishRelease rejected for %s", iid)
	}
	inst.releaseID = rel
	inst.enabled = true
	inst.generation++
	inst.activeReplicaID = ""
	inst.consecutiveFailures = 0
	inst.retryAfter = nil
	s.instances[iid] = inst
	return nil
}

func (s *boundedSchedulerScaffold) ClaimReplica(iid, nid string) (string, error) {
	now := s.clk.Now()
	n, ok := s.nodes[nid]
	if !ok || !n.heartbeatUntil.After(now) || n.draining {
		return "", fmt.Errorf("node %s ineligible", nid)
	}
	inst, ok := s.instances[iid]
	if !ok || !inst.enabled {
		return "", fmt.Errorf("instance %s disabled", iid)
	}
	if inst.retryAfter != nil && now.Before(*inst.retryAfter) {
		return "", fmt.Errorf("instance %s in backoff", iid)
	}
	if s.liveCountForInst(iid, now) >= inst.targetReplicas {
		return "", fmt.Errorf("instance %s at target", iid)
	}
	if s.nodeBlocked(iid, nid, now) {
		return "", fmt.Errorf("node %s blocked for %s", nid, iid)
	}
	if s.liveCountOnBoot(nid, n.bootID, n.incarnation, now) >= n.capacity {
		return "", fmt.Errorf("node %s at capacity", nid)
	}
	until := now.Add(s.leaseDuration)
	if until.After(n.heartbeatUntil) {
		until = n.heartbeatUntil
	}
	if !until.After(now) {
		return "", fmt.Errorf("non-positive lease")
	}
	s.nextSeq++
	rid := fmt.Sprintf("srp_mbt_%d", s.nextSeq)
	inst.lastEpoch++
	s.instances[iid] = inst
	s.replicas[rid] = boundedReplicaState{
		id:              rid,
		instanceID:      iid,
		releaseID:       inst.releaseID,
		nodeID:          nid,
		bootID:          n.bootID,
		nodeIncarnation: n.incarnation,
		generation:      inst.generation,
		epoch:           inst.lastEpoch,
		state:           "Preparing",
		leaseUntil:      until,
	}
	return rid, nil
}

func (s *boundedSchedulerScaffold) ReconcileBounded(iid string) (string, bool, error) {
	now := s.clk.Now()
	inst, ok := s.instances[iid]
	if !ok {
		return "", false, fmt.Errorf("missing instance %s", iid)
	}
	effectiveTarget := inst.targetReplicas
	if !inst.enabled {
		effectiveTarget = 0
	}
	if s.activeCountForInst(iid, now) > effectiveTarget {
		// Pick lowest numeric replica sequence (matches Quint lowest-rid tie-breaker).
		var bestRID string
		for rid, r := range s.replicas {
			if r.instanceID == iid && s.isActiveDesired(r, now) {
				if bestRID == "" || r.epoch < s.replicas[bestRID].epoch {
					bestRID = rid
				}
			}
		}
		if bestRID == "" {
			return "", false, fmt.Errorf("no surplus replica found")
		}
		r := s.replicas[bestRID]
		r.retiring = true
		s.replicas[bestRID] = r
		return "", true, nil
	}
	var cands []string
	for nid, n := range s.nodes {
		if !n.heartbeatUntil.After(now) || n.draining {
			continue
		}
		if s.nodeBlocked(iid, nid, now) {
			continue
		}
		if s.liveCountOnBoot(nid, n.bootID, n.incarnation, now) >= n.capacity {
			continue
		}
		cands = append(cands, nid)
	}
	if len(cands) == 0 {
		return "", false, fmt.Errorf("no eligible candidates")
	}
	sort.Slice(cands, func(i, j int) bool {
		ni, nj := s.nodes[cands[i]], s.nodes[cands[j]]
		li := s.liveCountOnBoot(ni.nodeID, ni.bootID, ni.incarnation, now)
		lj := s.liveCountOnBoot(nj.nodeID, nj.bootID, nj.incarnation, now)
		if li != lj {
			return li < lj
		}
		return ni.nodeID < nj.nodeID
	})
	rid, err := s.ClaimReplica(iid, cands[0])
	return rid, false, err
}

func (s *boundedSchedulerScaffold) canRenew(r boundedReplicaState, now time.Time) bool {
	n, ok := s.nodes[r.nodeID]
	if !ok || !n.heartbeatUntil.After(now) || n.draining {
		return false
	}
	inst, ok := s.instances[r.instanceID]
	if !ok || !inst.enabled || inst.generation != r.generation || inst.releaseID != r.releaseID {
		return false
	}
	if r.bootID != n.bootID || r.nodeIncarnation != n.incarnation {
		return false
	}
	if !s.isActiveDesired(r, now) {
		return false
	}
	return !now.Add(s.leaseDuration).After(n.heartbeatUntil)
}

func (s *boundedSchedulerScaffold) RenewReplica(rid string) error {
	now := s.clk.Now()
	r, ok := s.replicas[rid]
	if !ok || !s.canRenew(r, now) {
		return fmt.Errorf("cannot renew %s", rid)
	}
	req := now.Add(s.leaseDuration)
	if req.After(r.leaseUntil) {
		r.leaseUntil = req
	}
	s.replicas[rid] = r
	return nil
}

func (s *boundedSchedulerScaffold) RenewReplicaBatch(rids []string) error {
	now := s.clk.Now()
	req := now.Add(s.leaseDuration)
	for _, rid := range rids {
		r, ok := s.replicas[rid]
		if !ok || !s.canRenew(r, now) {
			continue
		}
		if req.After(r.leaseUntil) {
			r.leaseUntil = req
			s.replicas[rid] = r
		}
	}
	return nil
}

func (s *boundedSchedulerScaffold) ReportReplica(rid, newState string) error {
	now := s.clk.Now()
	r, ok := s.replicas[rid]
	if !ok || !s.isLiveReplica(r, now) {
		return fmt.Errorf("replica %s not live", rid)
	}
	n, ok := s.nodes[r.nodeID]
	if !ok || !n.heartbeatUntil.After(now) || r.bootID != n.bootID || r.nodeIncarnation != n.incarnation {
		return fmt.Errorf("replica %s fence mismatch", rid)
	}
	inst, ok := s.instances[r.instanceID]
	if !ok {
		return fmt.Errorf("missing instance %s", r.instanceID)
	}
	isCurrent := inst.enabled && inst.generation == r.generation && inst.releaseID == r.releaseID
	if newState == "Ready" {
		if n.draining || r.retiring || !isCurrent {
			return fmt.Errorf("ready rejected for %s", rid)
		}
		if r.state == "Ready" {
			return nil
		}
		r.state = "Ready"
		s.replicas[rid] = r
		inst.activeReplicaID = rid
		inst.consecutiveFailures = 0
		inst.retryAfter = nil
		s.instances[r.instanceID] = inst
		return nil
	}
	r.state = newState
	r.leaseUntil = now
	s.replicas[rid] = r
	if newState == "Failed" && isCurrent && !r.retiring {
		fails := inst.consecutiveFailures + 1
		if fails > 16 {
			fails = 16
		}
		inst.consecutiveFailures = fails
		delay := s.maxBackoff
		if fails <= 1 {
			delay = s.baseBackoff
		} else if fails == 2 {
			delay = s.baseBackoff * 2
			if delay > s.maxBackoff {
				delay = s.maxBackoff
			}
		}
		ra := now.Add(delay)
		inst.retryAfter = &ra
	}
	if inst.activeReplicaID == rid {
		inst.activeReplicaID = ""
	}
	s.instances[r.instanceID] = inst
	return nil
}

func (s *boundedSchedulerScaffold) Node(nid string) (boundedNodeState, bool) {
	n, ok := s.nodes[nid]
	return n, ok
}

func (s *boundedSchedulerScaffold) Instance(iid string) (boundedInstanceState, bool) {
	i, ok := s.instances[iid]
	return i, ok
}

func (s *boundedSchedulerScaffold) Replica(rid string) (boundedReplicaState, bool) {
	r, ok := s.replicas[rid]
	return r, ok
}

func replayBoundedSchedulerTrace(t *testing.T, tr *quintmbt.Trace) {
	t.Helper()
	if len(tr.States) == 0 {
		t.Fatal("empty trace")
	}
	clk := quintmbt.NewFakeClock(t0, time.Second)
	instMap := quintmbt.NewIDMap[string, string]()
	repMap := quintmbt.NewIDMap[int64, string]()

	qInstsVal, _ := tr.States[0].Field("instances")
	qInsts, err := qInstsVal.AsMap()
	if err != nil {
		t.Fatalf("init instances: %v", err)
	}
	concreteIIDs := make([]string, 0, len(qInsts))
	for _, e := range qInsts {
		qiid, _ := e.Key.AsString()
		cid := "pin_mbt_" + qiid
		if err := instMap.Bind(qiid, cid); err != nil {
			t.Fatal(err)
		}
		concreteIIDs = append(concreteIIDs, cid)
	}
	drv := newBoundedSchedulerScaffold(clk, concreteIIDs)
	assertBoundedSchedulerState(t, drv, clk.Now(), tr.States[0], instMap, repMap)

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
			clk.Tick()
		case "registerNode":
			nid := quintmbt.MustPickString(t, idx, picks, "nid")
			bid := quintmbt.MustPickString(t, idx, picks, "bid")
			capVal := quintmbt.MustPickInt64(t, idx, picks, "cap")
			if err := drv.RegisterNode(nid, bid, capVal); err != nil {
				t.Fatalf("state %d RegisterNode: %v", idx, err)
			}
		case "heartbeatNode":
			nid := quintmbt.MustPickString(t, idx, picks, "nid")
			bid := quintmbt.MustPickString(t, idx, picks, "bid")
			prevNode := mustQuintNode(t, tr.States[idx-1], nid)
			if err := drv.HeartbeatNode(nid, bid, prevNode.incarnation); err != nil {
				t.Fatalf("state %d HeartbeatNode: %v", idx, err)
			}
		case "drainNode":
			nid := quintmbt.MustPickString(t, idx, picks, "nid")
			if err := drv.DrainNode(nid); err != nil {
				t.Fatalf("state %d DrainNode: %v", idx, err)
			}
		case "setReplicaTarget":
			qiid := quintmbt.MustPickString(t, idx, picks, "iid")
			target := quintmbt.MustPickInt64(t, idx, picks, "target")
			cid, _ := instMap.Concrete(qiid)
			if err := drv.SetReplicaTarget(cid, target); err != nil {
				t.Fatalf("state %d SetReplicaTarget: %v", idx, err)
			}
		case "setInstanceEnabled":
			qiid := quintmbt.MustPickString(t, idx, picks, "iid")
			en := quintmbt.MustPickBool(t, idx, picks, "en")
			cid, _ := instMap.Concrete(qiid)
			if err := drv.SetInstanceEnabled(cid, en); err != nil {
				t.Fatalf("state %d SetInstanceEnabled: %v", idx, err)
			}
		case "publishRelease":
			qiid := quintmbt.MustPickString(t, idx, picks, "iid")
			rel := quintmbt.MustPickString(t, idx, picks, "rel")
			cid, _ := instMap.Concrete(qiid)
			if err := drv.PublishRelease(cid, rel); err != nil {
				t.Fatalf("state %d PublishRelease: %v", idx, err)
			}
		case "claimReplica":
			qiid := quintmbt.MustPickString(t, idx, picks, "iid")
			nid := quintmbt.MustPickString(t, idx, picks, "nid")
			cid, _ := instMap.Concrete(qiid)
			rid, err := drv.ClaimReplica(cid, nid)
			if err != nil {
				t.Fatalf("state %d ClaimReplica: %v", idx, err)
			}
			qNext := quintmbt.MustFieldInt64(t, tr.States[idx-1], "nextReplicaId")
			if err := repMap.Bind(qNext, rid); err != nil {
				t.Fatal(err)
			}
		case "reconcileBounded":
			qiid := quintmbt.MustPickString(t, idx, picks, "iid")
			cid, _ := instMap.Concrete(qiid)
			rid, retired, err := drv.ReconcileBounded(cid)
			if err != nil {
				t.Fatalf("state %d ReconcileBounded: %v", idx, err)
			}
			if !retired {
				qNext := quintmbt.MustFieldInt64(t, tr.States[idx-1], "nextReplicaId")
				if err := repMap.Bind(qNext, rid); err != nil {
					t.Fatal(err)
				}
			}
		case "renewReplica":
			qrid := quintmbt.MustPickInt64(t, idx, picks, "rid")
			rid, _ := repMap.Concrete(qrid)
			if err := drv.RenewReplica(rid); err != nil {
				t.Fatalf("state %d RenewReplica: %v", idx, err)
			}
		case "renewReplicaBatch":
			r1 := quintmbt.MustPickInt64(t, idx, picks, "r1")
			r2 := quintmbt.MustPickInt64(t, idx, picks, "r2")
			c1, _ := repMap.Concrete(r1)
			c2, _ := repMap.Concrete(r2)
			if err := drv.RenewReplicaBatch([]string{c1, c2}); err != nil {
				t.Fatalf("state %d RenewReplicaBatch: %v", idx, err)
			}
		case "reportReplica":
			qrid := quintmbt.MustPickInt64(t, idx, picks, "rid")
			qst := quintmbt.MustPickVariantTag(t, idx, picks, "st")
			rid, _ := repMap.Concrete(qrid)
			if err := drv.ReportReplica(rid, qst); err != nil {
				t.Fatalf("state %d ReportReplica: %v", idx, err)
			}
		default:
			t.Fatalf("state %d unknown action %q", idx, act)
		}

		assertBoundedSchedulerState(t, drv, clk.Now(), stVal, instMap, repMap)
	}
}

func assertBoundedSchedulerState(
	t *testing.T,
	drv boundedSchedulerDriver,
	now time.Time,
	qst quintmbt.State,
	instMap *quintmbt.IDMap[string, string],
	repMap *quintmbt.IDMap[int64, string],
) {
	t.Helper()
	qClock := quintmbt.MustFieldInt64(t, qst, "clock")
	wantNow := t0.Add(time.Duration(qClock) * time.Second)
	if !now.Equal(wantNow) {
		t.Fatalf("clock mismatch: got %v, want %v", now, wantNow)
	}

	qNodesVal, _ := qst.Field("nodes")
	qNodes, _ := qNodesVal.AsMap()
	for _, e := range qNodes {
		nid, _ := e.Key.AsString()
		rec, _ := e.Value.AsRecord()
		bid, _ := rec["bootId"].AsString()
		inc, _ := rec["incarnation"].AsInt64()
		capVal, _ := rec["capacity"].AsInt64()
		hb, _ := rec["heartbeatUntil"].AsInt64()
		draining, _ := rec["draining"].AsBool()
		got, ok := drv.Node(nid)
		if !ok {
			t.Fatalf("missing node %s", nid)
		}
		wantHB := t0.Add(time.Duration(hb) * time.Second)
		if got.bootID != bid || got.incarnation != inc || got.capacity != capVal ||
			!got.heartbeatUntil.Equal(wantHB) || got.draining != draining {
			t.Fatalf("node %s mismatch: got=%+v want=(boot=%s inc=%d cap=%d hb=%v drain=%v)",
				nid, got, bid, inc, capVal, wantHB, draining)
		}
	}

	qInstsVal, _ := qst.Field("instances")
	qInsts, _ := qInstsVal.AsMap()
	for _, e := range qInsts {
		qiid, _ := e.Key.AsString()
		rec, _ := e.Value.AsRecord()
		cid, _ := instMap.Concrete(qiid)
		got, ok := drv.Instance(cid)
		if !ok {
			t.Fatalf("missing instance %s", qiid)
		}
		qEn, _ := rec["enabled"].AsBool()
		qRel, _ := rec["releaseId"].AsString()
		qGen, _ := rec["generation"].AsInt64()
		qEp, _ := rec["lastEpoch"].AsInt64()
		qTarget, _ := rec["targetReplicas"].AsInt64()
		qAct, _ := rec["activeReplicaId"].AsInt64()
		qFails, _ := rec["consecutiveFailures"].AsInt64()
		qRetry, _ := rec["retryAfter"].AsInt64()
		wantAct := ""
		if qAct != 0 {
			wantAct, _ = repMap.Concrete(qAct)
		}
		if got.enabled != qEn || got.releaseID != qRel || got.generation != qGen ||
			got.lastEpoch != qEp || got.targetReplicas != qTarget ||
			got.activeReplicaID != wantAct || got.consecutiveFailures != qFails {
			t.Fatalf("instance %s mismatch: got=%+v want=(en=%v rel=%s gen=%d ep=%d target=%d act=%s fails=%d)",
				qiid, got, qEn, qRel, qGen, qEp, qTarget, wantAct, qFails)
		}
		if qRetry == -1 {
			if got.retryAfter != nil {
				t.Fatalf("instance %s retryAfter=%v, want nil", qiid, got.retryAfter)
			}
		} else {
			wantRetry := t0.Add(time.Duration(qRetry) * time.Second)
			if got.retryAfter == nil || !got.retryAfter.Equal(wantRetry) {
				t.Fatalf("instance %s retryAfter=%v, want %v", qiid, got.retryAfter, wantRetry)
			}
		}
	}

	qRepsVal, _ := qst.Field("replicas")
	qReps, _ := qRepsVal.AsMap()
	for _, e := range qReps {
		qrid, _ := e.Key.AsInt64()
		rec, _ := e.Value.AsRecord()
		rid, ok := repMap.Concrete(qrid)
		if !ok {
			t.Fatalf("unmapped replica %d", qrid)
		}
		got, ok := drv.Replica(rid)
		if !ok {
			t.Fatalf("missing replica %d (%s)", qrid, rid)
		}
		qIid, _ := rec["instanceId"].AsString()
		wantIid, _ := instMap.Concrete(qIid)
		qRel, _ := rec["releaseId"].AsString()
		qNid, _ := rec["nodeId"].AsString()
		qBid, _ := rec["bootId"].AsString()
		qInc, _ := rec["nodeIncarnation"].AsInt64()
		qGen, _ := rec["generation"].AsInt64()
		qEp, _ := rec["epoch"].AsInt64()
		qSt, _, _ := rec["state"].AsVariant()
		qLease, _ := rec["leaseUntil"].AsInt64()
		qRet, _ := rec["retiring"].AsBool()
		wantLease := t0.Add(time.Duration(qLease) * time.Second)
		if got.instanceID != wantIid || got.releaseID != qRel || got.nodeID != qNid ||
			got.bootID != qBid || got.nodeIncarnation != qInc || got.generation != qGen ||
			got.epoch != qEp || got.state != qSt || !got.leaseUntil.Equal(wantLease) ||
			got.retiring != qRet {
			t.Fatalf("replica %d mismatch: got=%+v want=(inst=%s rel=%s node=%s boot=%s inc=%d gen=%d ep=%d st=%s lease=%v ret=%v)",
				qrid, got, wantIid, qRel, qNid, qBid, qInc, qGen, qEp, qSt, wantLease, qRet)
		}
	}
}
