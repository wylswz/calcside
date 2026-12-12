package serving

import (
	"context"
	"encoding/json"
	"errors"
	"sync/atomic"
	"testing"
	"time"

	"calcside/cmd/calcside/internal/scheduler"
	"calcside/internal/runtime"
	"calcside/internal/store"
	"calcside/internal/store/storetest"
	"calcside/internal/types"

	_ "calcside/cmd/calcside/internal/gormstore"
)

type fakeNow struct{ t atomic.Int64 }

// t holds a unix nanosecond timestamp.
func (f *fakeNow) Now() time.Time          { return time.Unix(0, f.t.Load()).UTC() }
func (f *fakeNow) Advance(d time.Duration) { f.t.Add(int64(d)) }

type fakeSecrets struct {
	calls atomic.Int64
	out   []runtime.Secret
}

func (f *fakeSecrets) Resolve(ctx context.Context, ws string, in map[string]runtime.SecretSpec) ([]runtime.Secret, map[string]runtime.SecretSpec, error) {
	f.calls.Add(1)
	return f.out, nil, nil
}

func newSvc(t *testing.T, clock *fakeNow) (*Service, store.Store, *fakeSecrets) {
	t.Helper()
	dsn := storetest.SQLite(t)
	st, err := store.Open(context.Background(), types.DriverSQLite, dsn)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { st.Close() })
	sec := &fakeSecrets{}
	sch, err := scheduler.New(scheduler.Options{
		Store: st, Now: clock.Now, LeaseDuration: 10 * time.Second, NodeTTL: 30 * time.Second,
	})
	if err != nil {
		t.Fatal(err)
	}
	svc, err := New(Options{
		Store: st, Secrets: sec, Scheduler: sch,
		GlobalPolicies: map[string]string{"g": "package g"},
		Now:            clock.Now,
	})
	if err != nil {
		t.Fatal(err)
	}
	return svc, st, sec
}

var t0 = time.Now().UTC().Truncate(time.Second)

func svcRelease(t *testing.T, st store.Store, secrets bool) *store.ServingRelease {
	spec := `{"capabilities":{"fs":{}}}`
	if secrets {
		spec = `{"capabilities":{"fs":{}},"secrets":{"T":{"source":"vault","ref":"v/t"}}}`
	}
	r, err := store.NewServingRelease("ws_1", "usr_1", json.RawMessage(spec), runtime.PolicyBundle{
		Global: map[string]string{"rel": "package rel"},
		User:   map[string]string{"u": "package u"},
	}, runtime.ProgramBundle{
		Sources:     map[string][]byte{"main.star": []byte(`def main(i): return {}`)},
		InputSchema: json.RawMessage(`{}`), OutputSchema: json.RawMessage(`{}`),
	}, t0)
	if err != nil {
		t.Fatal(err)
	}
	if err := st.CreateServingRelease(context.Background(), r); err != nil {
		t.Fatal(err)
	}
	return r
}

func seedUser(t *testing.T, st store.Store) *store.User {
	u, err := st.UpsertUserByEmail(context.Background(), "u@x.com", "U", "sub")
	if err != nil {
		t.Fatal(err)
	}
	return u
}

func seedInst(t *testing.T, st store.Store, rel *store.ServingRelease, u *store.User) *store.PersistentInstance {
	inst := &store.PersistentInstance{WorkspaceID: "ws_1", UserID: u.ID, ReleaseID: rel.ID,
		Enabled: true, CreatedAt: t0, UpdatedAt: t0}
	if err := st.CreatePersistentInstance(context.Background(), inst); err != nil {
		t.Fatal(err)
	}
	return inst
}

func reg(t *testing.T, svc *Service, node, boot string, cap int) *runtime.NodeIdentity {
	t.Helper()
	r, err := svc.RegisterNode(context.Background(), &runtime.NodeRegisterRequest{
		NodeID: node, BootID: boot, Capacity: cap, Addr: "10.0.0.1:8090"})
	if err != nil {
		t.Fatal(err)
	}
	return &r.Node
}

func TestRegisterAndReconcile(t *testing.T) {
	clk := &fakeNow{}
	clk.t.Store(t0.UnixNano())
	svc, st, _ := newSvc(t, clk)
	u := seedUser(t, st)
	rel := svcRelease(t, st, false)
	inst := seedInst(t, st, rel, u)

	id := reg(t, svc, "n1", "b1", 4)
	if id.Incarnation != 1 {
		t.Fatalf("incarnation %d", id.Incarnation)
	}
	// One replica was claimed on registration.
	cur, err := st.GetCurrentServingReplica(context.Background(), inst.ID)
	if err != nil || cur.State != store.ServingReplicaPreparing || cur.Epoch != 1 {
		t.Fatalf("claim: %v %+v", err, cur)
	}
	// Idempotent re-register, same incarnation.
	id2 := reg(t, svc, "n1", "b1", 4)
	if id2.Incarnation != 1 || id2.BootID != "b1" {
		t.Fatalf("re-register: %+v", id2)
	}
	// Old boot rejected after a new one takes over.
	reg(t, svc, "n1", "b2", 4)
	if _, err := svc.RegisterNode(context.Background(), &runtime.NodeRegisterRequest{
		NodeID: "n1", BootID: "b1", Capacity: 4, Addr: "10.0.0.1:8090"}); !errors.Is(err, runtime.ErrStaleEpoch) {
		t.Fatalf("old boot: %v", err)
	}
	// Invalid advertised endpoints are rejected before persistence —
	// there is no allowlist, but the addr must still be a valid
	// host:port.
	for _, addr := range []string{"", "http://evil:8090", "0.0.0.0:8090", "host:0"} {
		if _, err := svc.RegisterNode(context.Background(), &runtime.NodeRegisterRequest{
			NodeID: "ghost", BootID: "b", Capacity: 4, Addr: addr}); !errors.Is(err, runtime.ErrBadSpec) {
			t.Fatalf("addr %q: %v", addr, err)
		}
	}
	if nodes, _ := st.ListServingNodes(context.Background(), clk.Now()); len(nodes) != 1 || nodes[0].NodeID != "n1" {
		t.Fatalf("rejected registrations persisted: %+v", nodes)
	}
}

// TestRegistrationSharedAcrossServices proves the shared store is the
// membership authority: a worker that registers through one API
// service is visible to a second service over the same database, an
// expired-but-current boot renews through sync, and a tuple that never
// registered cannot enroll via heartbeat.
func TestRegistrationSharedAcrossServices(t *testing.T) {
	clk := &fakeNow{}
	clk.t.Store(t0.UnixNano())
	svcA, st, _ := newSvc(t, clk)

	// Second API process: own scheduler + service, same store.
	schB, err := scheduler.New(scheduler.Options{
		Store: st, Now: clk.Now, LeaseDuration: 10 * time.Second, NodeTTL: 30 * time.Second,
	})
	if err != nil {
		t.Fatal(err)
	}
	svcB, err := New(Options{Store: st, Secrets: &fakeSecrets{}, Scheduler: schB, Now: clk.Now})
	if err != nil {
		t.Fatal(err)
	}

	id := reg(t, svcA, "n1", "b1", 4)
	refs, err := schB.Nodes(context.Background())
	if err != nil || len(refs) != 1 || refs[0].NodeID != "n1" || refs[0].Addr != "10.0.0.1:8090" {
		t.Fatalf("service B membership: %v %+v", err, refs)
	}
	if _, err := svcB.SyncNode(context.Background(), &runtime.NodeSyncRequest{
		Node: *id, Capacity: 4}); err != nil {
		t.Fatalf("service B sync of A-registered boot: %v", err)
	}

	// Let the heartbeat lapse past the node TTL, then sync again:
	// the current boot renews — expiry alone never retires a boot.
	clk.Advance(31 * time.Second)
	if refs, _ := schB.Nodes(context.Background()); len(refs) != 0 {
		t.Fatalf("expired node still live: %+v", refs)
	}
	if _, err := svcB.SyncNode(context.Background(), &runtime.NodeSyncRequest{
		Node: *id, Capacity: 4}); err != nil {
		t.Fatalf("renew after expiry: %v", err)
	}
	if refs, _ := schB.Nodes(context.Background()); len(refs) != 1 {
		t.Fatalf("node did not rejoin after renewal: %+v", refs)
	}

	// A tuple that never registered cannot heartbeat-enroll.
	if _, err := svcB.SyncNode(context.Background(), &runtime.NodeSyncRequest{
		Node:     runtime.NodeIdentity{NodeID: "ghost", BootID: "b", Incarnation: 1},
		Capacity: 4}); !errors.Is(err, runtime.ErrStaleEpoch) {
		t.Fatalf("unknown tuple sync: %v", err)
	}
	nodes, _ := st.ListServingNodes(context.Background(), clk.Now())
	if len(nodes) != 1 || nodes[0].NodeID != "n1" {
		t.Fatalf("sync enrolled an unknown node: %+v", nodes)
	}
}

func TestPrepareAndSync(t *testing.T) {
	clk := &fakeNow{}
	clk.t.Store(t0.UnixNano())
	svc, st, sec := newSvc(t, clk)
	u := seedUser(t, st)
	sec.out = []runtime.Secret{{Name: "T", Value: "v", Source: types.SecretVault}}
	rel := svcRelease(t, st, true)
	inst := seedInst(t, st, rel, u)
	id := reg(t, svc, "n1", "b1", 4)
	cur, err := st.GetCurrentServingReplica(context.Background(), inst.ID)
	if err != nil {
		t.Fatal(err)
	}
	// PrepareReplica returns the full self-contained payload.
	resp, err := svc.PrepareReplica(context.Background(), &runtime.NodePrepareRequest{
		Node: *id,
		Assignment: runtime.ReplicaAssignment{
			ReplicaID: cur.ID, InstanceID: inst.ID, ReleaseID: rel.ID,
			Generation: inst.Generation, Epoch: cur.Epoch,
		},
	})
	if err != nil {
		t.Fatal(err)
	}
	preq := resp.Request
	if preq.InstanceID != cur.ID || preq.ReleaseID != rel.ID ||
		preq.Generation != inst.Generation || preq.Epoch != cur.Epoch ||
		preq.Owner.UserID != u.ID || len(preq.Secrets) != 1 ||
		preq.Policies.Global["server/g"] != "package g" ||
		preq.Policies.Global["release/rel"] != "package rel" ||
		preq.Policies.User["u"] != "package u" {
		t.Fatalf("payload: %+v", preq)
	}
	if sec.calls.Load() != 1 {
		t.Fatalf("resolver calls %d", sec.calls.Load())
	}
	// A stale-boot prepare rejects.
	if _, err := svc.PrepareReplica(context.Background(), &runtime.NodePrepareRequest{
		Node: runtime.NodeIdentity{NodeID: "n1", BootID: "old", Incarnation: 1},
		Assignment: runtime.ReplicaAssignment{ReplicaID: cur.ID, InstanceID: inst.ID,
			ReleaseID: rel.ID, Generation: inst.Generation, Epoch: cur.Epoch},
	}); !errors.Is(err, runtime.ErrStaleEpoch) {
		t.Fatalf("stale prepare: %v", err)
	}
	// Report ready via sync: audit lands, active pointer set.
	report := runtime.ReplicaReport{
		ReportID: "r1",
		Assignment: runtime.ReplicaAssignment{
			ReplicaID: cur.ID, InstanceID: inst.ID, ReleaseID: rel.ID,
			Generation: inst.Generation, Epoch: cur.Epoch,
		},
		State: store.ServingReplicaReady,
		Audit: runtime.AuditBatch{Events: []runtime.AuditEvent{{
			Ts: t0, UserID: "spoof", InstanceID: "spoof",
			Capability: types.CapFS, Op: "write",
			Phase: types.PhaseAfter, Decision: types.DecisionAllow,
		}}},
	}
	sync, err := svc.SyncNode(context.Background(), &runtime.NodeSyncRequest{
		Node: *id, Capacity: 4, Reports: []runtime.ReplicaReport{report},
		Inventory: []runtime.ReplicaAssignment{report.Assignment},
	})
	if err != nil {
		t.Fatal(err)
	}
	if len(sync.AcknowledgedReports) != 1 || sync.AcknowledgedReports[0] != "r1" {
		t.Fatalf("ack: %+v", sync.AcknowledgedReports)
	}
	got, _ := st.GetPersistentInstance(context.Background(), "ws_1", inst.ID)
	if got.ActiveReplicaID != cur.ID {
		t.Fatalf("active: %+v", got)
	}
	evs, err := st.ListAuditEvents(context.Background(), store.AuditFilter{WorkspaceID: "ws_1"})
	if err != nil || len(evs) != 1 {
		t.Fatalf("audit: %v %d", err, len(evs))
	}
	if evs[0].UserID != u.ID || evs[0].InstanceID != inst.ID || evs[0].WorkspaceID != "ws_1" {
		t.Fatalf("audit identity not forced: %+v", evs[0])
	}
	// Retried report with the same id dedups events.
	if _, err := svc.SyncNode(context.Background(), &runtime.NodeSyncRequest{
		Node: *id, Capacity: 4, Reports: []runtime.ReplicaReport{report},
		Inventory: []runtime.ReplicaAssignment{report.Assignment},
	}); err != nil {
		t.Fatal(err)
	}
	evs, _ = st.ListAuditEvents(context.Background(), store.AuditFilter{WorkspaceID: "ws_1"})
	if len(evs) != 1 {
		t.Fatalf("dup audit inserted: %d", len(evs))
	}
	// Sync from a stale boot is refused outright.
	if _, err := svc.SyncNode(context.Background(), &runtime.NodeSyncRequest{
		Node: runtime.NodeIdentity{NodeID: "n1", BootID: "old", Incarnation: 1}, Capacity: 4,
	}); !errors.Is(err, runtime.ErrStaleEpoch) {
		t.Fatalf("stale sync: %v", err)
	}
}

func TestBackoffAndHandover(t *testing.T) {
	clk := &fakeNow{}
	clk.t.Store(t0.UnixNano())
	svc, st, _ := newSvc(t, clk)
	u := seedUser(t, st)
	rel := svcRelease(t, st, false)
	inst := seedInst(t, st, rel, u)
	id := reg(t, svc, "n1", "b1", 4)
	cur, _ := st.GetCurrentServingReplica(context.Background(), inst.ID)
	// Failed prepare report: audit kept, backoff set.
	rep := runtime.ReplicaReport{
		ReportID: "f1",
		Assignment: runtime.ReplicaAssignment{ReplicaID: cur.ID, InstanceID: inst.ID,
			ReleaseID: rel.ID, Generation: inst.Generation, Epoch: cur.Epoch},
		State: store.ServingReplicaFailed, ErrorCode: "invalid_program",
		Audit: runtime.AuditBatch{Events: []runtime.AuditEvent{{
			Ts: t0, Capability: types.CapFS, Op: "write",
			Phase: types.PhaseAfter, Decision: types.DecisionDeny,
		}}},
	}
	if _, err := svc.SyncNode(context.Background(), &runtime.NodeSyncRequest{
		Node: *id, Capacity: 4, Reports: []runtime.ReplicaReport{rep},
	}); err != nil {
		t.Fatal(err)
	}
	got, _ := st.GetPersistentInstance(context.Background(), "ws_1", inst.ID)
	if got.ConsecutiveFailures != 1 || got.RetryAfter == nil || got.RetryAfter.Before(clk.Now().Add(4*time.Second)) {
		t.Fatalf("backoff: %+v", got)
	}
	// Reclaim blocked until retry-after.
	if err := svc.Reconcile(context.Background()); err != nil {
		t.Fatal(err)
	}
	cur2, _ := st.GetCurrentServingReplica(context.Background(), inst.ID)
	if cur2.ID != cur.ID {
		t.Fatal("claimed during backoff")
	}
	clk.Advance(6 * time.Second)
	// The old lease has also expired; a fresh claim succeeds.
	if err := svc.Reconcile(context.Background()); err != nil {
		t.Fatal(err)
	}
	cur3, err := st.GetCurrentServingReplica(context.Background(), inst.ID)
	if err != nil || cur3.ID == cur.ID || cur3.Epoch != cur.Epoch+1 {
		t.Fatalf("fresh claim: %v %+v", err, cur3)
	}
}

type batchSpyStore struct {
	store.Store
	singleRenews atomic.Int64
	batchRenews  atomic.Int64
}

func (s *batchSpyStore) RenewServingReplica(ctx context.Context, f store.ServingReplicaFence, now, until time.Time) (bool, error) {
	s.singleRenews.Add(1)
	return s.Store.RenewServingReplica(ctx, f, now, until)
}

func (s *batchSpyStore) RenewServingReplicasBatch(ctx context.Context, nf store.ServingNodeFence, fences []store.ServingReplicaFence, now, until time.Time) (map[string]bool, error) {
	s.batchRenews.Add(1)
	return s.Store.RenewServingReplicasBatch(ctx, nf, fences, now, until)
}

func TestSyncBatchLeaseRenewalAndDraining(t *testing.T) {
	clk := &fakeNow{}
	clk.t.Store(t0.UnixNano())
	dsn := storetest.SQLite(t)
	raw, err := store.Open(context.Background(), types.DriverSQLite, dsn)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { raw.Close() })
	spy := &batchSpyStore{Store: raw}
	sch, err := scheduler.New(scheduler.Options{
		Store: spy, Now: clk.Now, LeaseDuration: 10 * time.Second, NodeTTL: 30 * time.Second,
	})
	if err != nil {
		t.Fatal(err)
	}
	svc, err := New(Options{Store: spy, Secrets: &fakeSecrets{}, Scheduler: sch, Now: clk.Now})
	if err != nil {
		t.Fatal(err)
	}
	u := seedUser(t, spy)
	rel := svcRelease(t, spy, false)
	// Create 12 distinct persistent instances, all placed on n1 (capacity 32).
	for i := 0; i < 12; i++ {
		seedInst(t, spy, rel, u)
	}
	id := reg(t, svc, "n1", "b1", 32)
	resp, err := svc.SyncNode(context.Background(), &runtime.NodeSyncRequest{Node: *id, Capacity: 32})
	if err != nil || len(resp.Assignments) != 12 {
		t.Fatalf("initial sync: err=%v assignments=%d", err, len(resp.Assignments))
	}

	// Renew all 12 replicas in ONE batched call — zero per-replica RenewServingReplica calls!
	clk.Advance(3 * time.Second)
	resp2, err := svc.SyncNode(context.Background(), &runtime.NodeSyncRequest{
		Node: *id, Capacity: 32, Inventory: resp.Assignments,
	})
	if err != nil || len(resp2.Assignments) != 12 {
		t.Fatalf("batch renew sync: err=%v assignments=%d", err, len(resp2.Assignments))
	}
	if spy.singleRenews.Load() != 0 {
		t.Fatalf("expected 0 single renewals, got %d", spy.singleRenews.Load())
	}
	if spy.batchRenews.Load() != 1 {
		t.Fatalf("expected 1 batched renewal, got %d", spy.batchRenews.Load())
	}

	// Draining sync marks node draining immediately, returns empty assignments,
	// and prevents subsequent non-draining heartbeats from re-enabling the boot.
	drainResp, err := svc.SyncNode(context.Background(), &runtime.NodeSyncRequest{
		Node: *id, Capacity: 32, Draining: true,
	})
	if err != nil || len(drainResp.Assignments) != 0 {
		t.Fatalf("drain sync: err=%v assignments=%d", err, len(drainResp.Assignments))
	}
	liveNodes, err := spy.ListServingNodes(context.Background(), clk.Now())
	if err != nil || len(liveNodes) != 0 {
		t.Fatalf("draining node still listed as live: %+v %v", liveNodes, err)
	}
	if _, err := svc.SyncNode(context.Background(), &runtime.NodeSyncRequest{Node: *id, Capacity: 32}); !errors.Is(err, runtime.ErrStaleEpoch) {
		t.Fatalf("expected stale rejection after drain, got %v", err)
	}
}
