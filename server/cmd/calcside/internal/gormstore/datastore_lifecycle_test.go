package gormstore

import (
	"context"
	"encoding/json"
	"fmt"
	"regexp"
	"strings"
	"sync"
	"testing"
	"time"

	glogger "gorm.io/gorm/logger"

	"calcside/internal/runtime"
	"calcside/internal/store"
	"calcside/internal/types"
)

type sqlTrace struct {
	sql  string
	rows int64
}

type queryRecorder struct {
	mu      sync.Mutex
	entries []sqlTrace
}

func (q *queryRecorder) LogMode(glogger.LogLevel) glogger.Interface { return q }
func (q *queryRecorder) Info(context.Context, string, ...any)       {}
func (q *queryRecorder) Warn(context.Context, string, ...any)       {}
func (q *queryRecorder) Error(context.Context, string, ...any)      {}
func (q *queryRecorder) Trace(_ context.Context, _ time.Time, fc func() (string, int64), _ error) {
	s, rows := fc()
	q.mu.Lock()
	q.entries = append(q.entries, sqlTrace{sql: s, rows: rows})
	q.mu.Unlock()
}

func (q *queryRecorder) reset() {
	q.mu.Lock()
	q.entries = nil
	q.mu.Unlock()
}

func (q *queryRecorder) snapshot() []sqlTrace {
	q.mu.Lock()
	defer q.mu.Unlock()
	out := make([]sqlTrace, len(q.entries))
	copy(out, q.entries)
	return out
}

func TestPoolConfigAndSimpleProtocol(t *testing.T) {
	for _, b := range backends(t) {
		t.Run(string(b.driver), func(t *testing.T) {
			opts := store.PoolConfig{
				MaxOpenConns:    4,
				MaxIdleConns:    2,
				ConnMaxLifetime: 10 * time.Minute,
				ConnMaxIdleTime: 2 * time.Minute,
				SimpleProtocol:  true,
			}
			st, err := openWithOptions(t.Context(), b.driver, b.newDSN(t), opts)
			if err != nil {
				t.Fatalf("openWithOptions: %v", err)
			}
			t.Cleanup(func() { _ = st.Close() })
			d := st.(*sqlDB)
			rawDB, err := d.g.DB()
			if err != nil {
				t.Fatal(err)
			}
			if got := rawDB.Stats().MaxOpenConnections; got != 4 {
				t.Fatalf("MaxOpenConnections = %d, want 4", got)
			}
			u, err := st.UpsertUserByEmail(t.Context(), "pool@example.com", "pool", "")
			if err != nil {
				t.Fatal(err)
			}
			// Exercise concurrent parameterized queries through simple protocol.
			var wg sync.WaitGroup
			errCh := make(chan error, 16)
			for i := 0; i < 16; i++ {
				wg.Add(1)
				go func() {
					defer wg.Done()
					if _, err := st.GetUser(t.Context(), u.ID); err != nil {
						errCh <- err
					}
				}()
			}
			wg.Wait()
			close(errCh)
			for err := range errCh {
				t.Fatalf("concurrent simple-protocol query failed: %v", err)
			}
		})
	}
}

func TestExecutionActivityBoundedAggregateAndListInstancesBounds(t *testing.T) {
	for _, b := range backends(t) {
		t.Run(string(b.driver), func(t *testing.T) {
			d := openTest(t, b.driver, b.newDSN(t))
			ctx := t.Context()
			u, err := d.UpsertUserByEmail(ctx, "agg@example.com", "agg", "")
			if err != nil {
				t.Fatal(err)
			}
			ws := store.PersonalWorkspaceID(u.ID)
			base := time.Now().UTC().Truncate(time.Second).Add(-2 * time.Hour)

			var instIDs []string
			for i := 0; i < 5; i++ {
				in := &store.Instance{
					UserID: u.ID, WorkspaceID: ws, Spec: json.RawMessage(`{}`),
					Status: types.InstanceRunning, CreatedAt: base.Add(time.Duration(i) * time.Minute),
					LastActiveAt: base.Add(time.Duration(i) * time.Minute),
					ExpiresAt:    base.Add(4 * time.Hour),
				}
				if err := d.CreateInstance(ctx, in); err != nil {
					t.Fatal(err)
				}
				instIDs = append(instIDs, in.ID)
			}

			// Seed 25 executions on instIDs[0] and 20 on instIDs[1].
			for i := 0; i < 25; i++ {
				st := types.ExecOK
				et := types.ExecErrorType("")
				if i%5 == 0 {
					st = types.ExecError
					et = types.ErrPolicyDenied
				} else if i%7 == 0 {
					st = types.ExecError
					et = types.ErrRuntime
				}
				if err := d.CreateExecution(ctx, &store.Execution{
					WorkspaceID: ws, InstanceID: instIDs[0], UserID: u.ID,
					Status: st, ErrorType: et,
					CreatedAt: base.Add(time.Duration(i) * time.Second),
				}); err != nil {
					t.Fatal(err)
				}
			}
			for i := 0; i < 20; i++ {
				st := types.ExecOK
				et := types.ExecErrorType("")
				if i == 19 {
					st = types.ExecError
					et = types.ErrRuntime
				}
				if err := d.CreateExecution(ctx, &store.Execution{
					WorkspaceID: ws, InstanceID: instIDs[1], UserID: u.ID,
					Status: st, ErrorType: et,
					CreatedAt: base.Add(time.Duration(i) * time.Second),
				}); err != nil {
					t.Fatal(err)
				}
			}

			rec := &queryRecorder{}
			d.g.Logger = rec

			act, err := d.ExecutionActivity(ctx, instIDs[:3])
			if err != nil {
				t.Fatalf("ExecutionActivity: %v", err)
			}
			if a := act[instIDs[0]]; a == nil || a.Runs != 25 || a.DeniedRuns != 5 || a.FailedRuns != 3 || a.LastStatus != string(types.ExecOK) || a.LastRunAt == nil {
				t.Fatalf("inst0 activity = %+v, want runs=25 denied=5 failed=3 last=ok", a)
			}
			if a := act[instIDs[1]]; a == nil || a.Runs != 20 || a.DeniedRuns != 0 || a.FailedRuns != 1 || a.LastStatus != string(types.ExecError) || a.LastRunAt == nil {
				t.Fatalf("inst1 activity = %+v, want runs=20 denied=0 failed=1 last=error", a)
			}
			if act[instIDs[2]] != nil {
				t.Fatalf("inst2 unexpectedly had activity: %+v", act[instIDs[2]])
			}

			// Prove ExecutionActivity never scanned all 45 rows into application memory.
			traces := rec.snapshot()
			if len(traces) != 2 {
				t.Fatalf("expected 2 bounded aggregate queries, got %d", len(traces))
			}
			for _, tr := range traces {
				if tr.rows > 2 {
					t.Fatalf("query returned %d rows (> 2 active instances), full history loaded: %s", tr.rows, tr.sql)
				}
			}
			if !strings.Contains(strings.ToUpper(traces[0].sql), "GROUP BY") {
				t.Fatalf("first query must aggregate in SQL with GROUP BY: %s", traces[0].sql)
			}

			// Verify ListInstances pagination bounds.
			p1, err := d.ListInstances(ctx, store.InstanceFilter{WorkspaceID: ws, Limit: 2, Offset: 0})
			if err != nil || len(p1) != 2 {
				t.Fatalf("page 1: len=%d err=%v", len(p1), err)
			}
			p2, err := d.ListInstances(ctx, store.InstanceFilter{WorkspaceID: ws, Limit: 2, Offset: 2})
			if err != nil || len(p2) != 2 {
				t.Fatalf("page 2: len=%d err=%v", len(p2), err)
			}
			if p1[0].ID == p2[0].ID || p1[1].ID == p2[0].ID {
				t.Fatalf("pages overlapped: %v vs %v", p1, p2)
			}
		})
	}
}

func TestBatchedAuditAndNoPostgresDummyUpdates(t *testing.T) {
	dummyUpdateRe := regexp.MustCompile(`(?i)UPDATE\s+\w+\s+SET\s+(\w+)\s*=\s*(\w+)\s+WHERE`)
	for _, b := range backends(t) {
		t.Run(string(b.driver), func(t *testing.T) {
			d := openTest(t, b.driver, b.newDSN(t))
			ctx := t.Context()
			u, err := d.UpsertUserByEmail(ctx, "batch@example.com", "batch", "")
			if err != nil {
				t.Fatal(err)
			}
			ws := store.PersonalWorkspaceID(u.ID)
			now := time.Now().UTC().Truncate(time.Second)

			evs := make([]store.AuditEvent, 25)
			servingEvs := make([]store.AuditEvent, 25)
			for i := 0; i < 25; i++ {
				evs[i] = store.AuditEvent{
					ID: store.NewID(store.PrefixAudit), WorkspaceID: ws, UserID: u.ID,
					InstanceID: "ins_batch", Ts: now.Add(time.Duration(i) * time.Millisecond),
					Capability: types.CapNet, Op: "get", Phase: types.PhaseBefore, Decision: types.DecisionAllow,
				}
				servingEvs[i] = store.AuditEvent{
					ID: fmt.Sprintf("aud_srv_%02d", i), WorkspaceID: ws, UserID: u.ID,
					InstanceID: "pin_batch", Ts: now.Add(time.Duration(i) * time.Millisecond),
					Capability: types.CapNet, Op: "get", Phase: types.PhaseBefore, Decision: types.DecisionAllow,
				}
			}

			rec := &queryRecorder{}
			d.g.Logger = rec

			if err := d.InsertAuditEvents(ctx, evs); err != nil {
				t.Fatalf("InsertAuditEvents: %v", err)
			}
			insertCount := 0
			for _, tr := range rec.snapshot() {
				if strings.HasPrefix(strings.ToUpper(strings.TrimSpace(tr.sql)), "INSERT") {
					insertCount++
				}
			}
			if insertCount != 1 {
				t.Fatalf("InsertAuditEvents(25) emitted %d INSERT statements, want 1 batched INSERT", insertCount)
			}

			rec.reset()
			if err := d.InsertServingAuditEvents(ctx, servingEvs); err != nil {
				t.Fatalf("InsertServingAuditEvents: %v", err)
			}
			insertCount = 0
			for _, tr := range rec.snapshot() {
				if strings.HasPrefix(strings.ToUpper(strings.TrimSpace(tr.sql)), "INSERT") {
					insertCount++
				}
			}
			if insertCount != 1 {
				t.Fatalf("InsertServingAuditEvents(25) emitted %d INSERT statements, want 1 batched INSERT", insertCount)
			}

			// Verify PostgreSQL never executes SQLite-only dummy self-updates on hot locking paths.
			if b.driver == types.DriverPostgres {
				rel, err := store.NewServingRelease(ws, u.ID, json.RawMessage(`{}`), runtime.PolicyBundle{}, runtime.ProgramBundle{
					Sources:      map[string][]byte{"main.star": []byte("def main(x):\n  return x\n")},
					InputSchema:  json.RawMessage(`{"type":"object"}`),
					OutputSchema: json.RawMessage(`{"type":"object"}`),
				}, now)
				if err != nil {
					t.Fatal(err)
				}
				if err := d.CreateServingRelease(ctx, rel); err != nil {
					t.Fatal(err)
				}
				pin := &store.PersistentInstance{
					ID: store.NewID(store.PrefixPersistentInstance), WorkspaceID: ws, UserID: u.ID,
					ReleaseID: rel.ID, Labels: map[string]string{}, Enabled: true, Generation: 1,
					CreatedAt: now, UpdatedAt: now,
				}
				if err := d.CreatePersistentInstance(ctx, pin); err != nil {
					t.Fatal(err)
				}

				rec.reset()
				node, err := d.RegisterServingNode(ctx, &store.ServingNode{
					NodeID: "n1", BootID: "b1", Addr: "10.0.0.1:8090", Capacity: 8,
					HeartbeatUntil: now.Add(time.Minute),
				}, now)
				if err != nil {
					t.Fatal(err)
				}
				if _, err := d.ClaimServingReplica(ctx, store.ServingReplicaClaim{
					ReplicaID: store.NewID(store.PrefixServingReplica), InstanceID: pin.ID,
					ReleaseID: rel.ID, NodeID: node.NodeID, BootID: node.BootID,
					NodeIncarnation: node.Incarnation, Generation: pin.Generation,
					ExpectedEpoch: 0, LeaseUntil: now.Add(time.Minute), Now: now,
				}); err != nil {
					t.Fatal(err)
				}
				if _, err := d.SetPersistentEnabled(ctx, ws, pin.ID, pin.Generation, false, now.Add(time.Second)); err != nil {
					t.Fatal(err)
				}
				for _, tr := range rec.snapshot() {
					if m := dummyUpdateRe.FindStringSubmatch(tr.sql); m != nil && strings.EqualFold(m[1], m[2]) {
						t.Fatalf("PostgreSQL emitted SQLite-only dummy self-update: %s", tr.sql)
					}
				}
			}
		})
	}
}

func TestRetentionPruningDeletesOnlyExpiredTerminalData(t *testing.T) {
	for _, b := range backends(t) {
		t.Run(string(b.driver), func(t *testing.T) {
			d := openTest(t, b.driver, b.newDSN(t))
			ctx := t.Context()
			u, err := d.UpsertUserByEmail(ctx, "retain@example.com", "retain", "")
			if err != nil {
				t.Fatal(err)
			}
			ws := store.PersonalWorkspaceID(u.ID)
			now := time.Now().UTC().Truncate(time.Second)
			oldTime := now.Add(-48 * time.Hour)
			cutoff := now.Add(-24 * time.Hour)
			freshTime := now.Add(-1 * time.Hour)

			// 1. Sessions: expired old vs active future.
			if err := d.CreateSession(ctx, &store.Session{Hash: "sess_old", UserID: u.ID, CreatedAt: oldTime, ExpiresAt: oldTime}); err != nil {
				t.Fatal(err)
			}
			if err := d.CreateSession(ctx, &store.Session{Hash: "sess_active", UserID: u.ID, CreatedAt: freshTime, ExpiresAt: now.Add(time.Hour)}); err != nil {
				t.Fatal(err)
			}
			if n, err := d.PruneExpiredSessions(ctx, cutoff, 100); err != nil || n != 1 {
				t.Fatalf("PruneExpiredSessions: n=%d err=%v", n, err)
			}
			if _, err := d.GetSession(ctx, "sess_old"); err == nil {
				t.Fatal("expired session still exists")
			}
			if _, err := d.GetSession(ctx, "sess_active"); err != nil {
				t.Fatalf("active session was wrongly pruned: %v", err)
			}

			// 2. Instances: old expired (terminal), old lost (non-terminal), running.
			endedOld := oldTime
			inExpired := &store.Instance{
				UserID: u.ID, WorkspaceID: ws, Spec: json.RawMessage(`{}`),
				Status: types.InstanceExpired, CreatedAt: oldTime, LastActiveAt: oldTime,
				ExpiresAt: oldTime, EndedAt: &endedOld,
			}
			inLost := &store.Instance{
				UserID: u.ID, WorkspaceID: ws, Spec: json.RawMessage(`{}`),
				Status: types.InstanceLost, CreatedAt: oldTime, LastActiveAt: oldTime,
				ExpiresAt: now.Add(time.Hour), EndedAt: &endedOld,
			}
			inRunning := &store.Instance{
				UserID: u.ID, WorkspaceID: ws, Spec: json.RawMessage(`{}`),
				Status: types.InstanceRunning, CreatedAt: oldTime, LastActiveAt: freshTime,
				ExpiresAt: now.Add(time.Hour),
			}
			for _, in := range []*store.Instance{inExpired, inLost, inRunning} {
				if err := d.CreateInstance(ctx, in); err != nil {
					t.Fatal(err)
				}
			}
			if n, err := d.PruneTerminalInstances(ctx, cutoff, 100); err != nil || n != 1 {
				t.Fatalf("PruneTerminalInstances: n=%d err=%v", n, err)
			}
			if _, err := d.GetInstance(ctx, ws, inExpired.ID); err == nil {
				t.Fatal("expired instance still exists")
			}
			if _, err := d.GetInstance(ctx, ws, inLost.ID); err != nil {
				t.Fatalf("lost instance wrongly pruned: %v", err)
			}
			if _, err := d.GetInstance(ctx, ws, inRunning.ID); err != nil {
				t.Fatalf("running instance wrongly pruned: %v", err)
			}

			// 3. Executions & AuditEvents & WorkspaceChanges.
			if err := d.CreateExecution(ctx, &store.Execution{ID: "exe_old", WorkspaceID: ws, InstanceID: inRunning.ID, UserID: u.ID, Status: types.ExecOK, CreatedAt: oldTime}); err != nil {
				t.Fatal(err)
			}
			if err := d.CreateExecution(ctx, &store.Execution{ID: "exe_fresh", WorkspaceID: ws, InstanceID: inRunning.ID, UserID: u.ID, Status: types.ExecOK, CreatedAt: freshTime}); err != nil {
				t.Fatal(err)
			}
			if n, err := d.PruneExecutions(ctx, cutoff, 100); err != nil || n != 1 {
				t.Fatalf("PruneExecutions: n=%d err=%v", n, err)
			}
			if _, err := d.GetExecution(ctx, ws, "exe_old"); err == nil {
				t.Fatal("old execution still exists")
			}
			if _, err := d.GetExecution(ctx, ws, "exe_fresh"); err != nil {
				t.Fatalf("fresh execution wrongly pruned: %v", err)
			}

			if err := d.InsertAuditEvents(ctx, []store.AuditEvent{
				{ID: "aud_old", WorkspaceID: ws, UserID: u.ID, InstanceID: inRunning.ID, Ts: oldTime, Capability: types.CapNet, Op: "get", Phase: types.PhaseBefore, Decision: types.DecisionAllow},
				{ID: "aud_fresh", WorkspaceID: ws, UserID: u.ID, InstanceID: inRunning.ID, Ts: freshTime, Capability: types.CapNet, Op: "get", Phase: types.PhaseBefore, Decision: types.DecisionAllow},
			}); err != nil {
				t.Fatal(err)
			}
			if n, err := d.PruneAuditEvents(ctx, cutoff, 100); err != nil || n != 1 {
				t.Fatalf("PruneAuditEvents: n=%d err=%v", n, err)
			}
			auds, err := d.ListAuditEvents(ctx, store.AuditFilter{WorkspaceID: ws})
			if err != nil || len(auds) != 1 || auds[0].ID != "aud_fresh" {
				t.Fatalf("audit after prune: %+v err=%v", auds, err)
			}

			if err := d.InsertChange(ctx, &store.WorkspaceChange{ID: "chg_old", WorkspaceID: ws, ByUserID: u.ID, Change: types.ChangeRenamed, CreatedAt: oldTime}); err != nil {
				t.Fatal(err)
			}
			if err := d.InsertChange(ctx, &store.WorkspaceChange{ID: "chg_fresh", WorkspaceID: ws, ByUserID: u.ID, Change: types.ChangeRenamed, CreatedAt: freshTime}); err != nil {
				t.Fatal(err)
			}
			if n, err := d.PruneWorkspaceChanges(ctx, cutoff, 100); err != nil || n != 1 {
				t.Fatalf("PruneWorkspaceChanges: n=%d err=%v", n, err)
			}
			chgs, err := d.ListChanges(ctx, ws, 10)
			if err != nil || len(chgs) != 1 || chgs[0].ID != "chg_fresh" {
				t.Fatalf("changes after prune: %+v err=%v", chgs, err)
			}

			// 4. Runs & Interrupts (active vs terminal).
			runOld := &runRow{ID: "run_old", WorkspaceID: ws, ApplicationID: "app_1", ReleaseID: "rel_1", UserID: u.ID, TriggerKind: store.RunTriggerInvoke, Status: store.RunSucceeded, CreatedAt: oldTime, UpdatedAt: oldTime, EndedAt: &endedOld}
			runActive := &runRow{ID: "run_active", WorkspaceID: ws, ApplicationID: "app_1", ReleaseID: "rel_1", UserID: u.ID, TriggerKind: store.RunTriggerInvoke, Status: store.RunRunning, CreatedAt: oldTime, UpdatedAt: oldTime}
			if err := d.g.Create([]*runRow{runOld, runActive}).Error; err != nil {
				t.Fatal(err)
			}
			if err := d.g.Create(&runStepRow{RunID: "run_old", Seq: 1, Attempt: 1, Entry: "main", Status: store.StepSucceeded, StartedAt: oldTime, EndedAt: &endedOld}).Error; err != nil {
				t.Fatal(err)
			}
			if n, err := d.PruneTerminalRuns(ctx, cutoff, 100); err != nil || n != 1 {
				t.Fatalf("PruneTerminalRuns: n=%d err=%v", n, err)
			}
			if _, err := d.GetRun(ctx, ws, "run_old"); err == nil {
				t.Fatal("old terminal run still exists")
			}
			if _, err := d.GetRun(ctx, ws, "run_active"); err != nil {
				t.Fatalf("active run wrongly pruned: %v", err)
			}

			intDone := &interruptRow{ID: "int_done", WorkspaceID: ws, ApplicationID: "app_1", RunID: "run_active", StepSeq: 1, Status: store.InterruptResolved, DispatchState: store.DispatchDone, CreatedAt: oldTime, UpdatedAt: oldTime}
			intQueued := &interruptRow{ID: "int_queued", WorkspaceID: ws, ApplicationID: "app_1", RunID: "run_active", StepSeq: 2, Status: store.InterruptResolved, DispatchState: store.DispatchQueued, CreatedAt: oldTime, UpdatedAt: oldTime}
			intPending := &interruptRow{ID: "int_pending", WorkspaceID: ws, ApplicationID: "app_1", RunID: "run_active", StepSeq: 3, Status: store.InterruptPending, DispatchState: "", CreatedAt: oldTime, UpdatedAt: oldTime}
			if err := d.g.Create([]*interruptRow{intDone, intQueued, intPending}).Error; err != nil {
				t.Fatal(err)
			}
			if n, err := d.PruneTerminalInterrupts(ctx, cutoff, 100); err != nil || n != 1 {
				t.Fatalf("PruneTerminalInterrupts: n=%d err=%v", n, err)
			}
			if _, err := d.GetInterrupt(ctx, ws, "int_done"); err == nil {
				t.Fatal("old terminal interrupt still exists")
			}
			if _, err := d.GetInterrupt(ctx, ws, "int_queued"); err != nil {
				t.Fatalf("queued interrupt wrongly pruned: %v", err)
			}
			if _, err := d.GetInterrupt(ctx, ws, "int_pending"); err != nil {
				t.Fatalf("pending interrupt wrongly pruned: %v", err)
			}

			// 5. Serving replicas: old expired/stopped vs live ready lease.
			repOld := &servingReplicaRow{
				ID: "rep_old", WorkspaceID: ws, InstanceID: "pin_1", ReleaseID: "rel_1",
				NodeID: "n1", BootID: "b1", NodeIncarnation: 1, Generation: 1, Epoch: 1,
				State: store.ServingReplicaStopped, LeaseUntil: oldTime, CreatedAt: oldTime, UpdatedAt: oldTime,
			}
			repLive := &servingReplicaRow{
				ID: "rep_live", WorkspaceID: ws, InstanceID: "pin_1", ReleaseID: "rel_1",
				NodeID: "n1", BootID: "b1", NodeIncarnation: 1, Generation: 1, Epoch: 2,
				State: store.ServingReplicaReady, LeaseUntil: now.Add(time.Hour), CreatedAt: oldTime, UpdatedAt: freshTime,
			}
			if err := d.g.Create([]*servingReplicaRow{repOld, repLive}).Error; err != nil {
				t.Fatal(err)
			}
			if n, err := d.PruneExpiredServingReplicas(ctx, cutoff, 100); err != nil || n != 1 {
				t.Fatalf("PruneExpiredServingReplicas: n=%d err=%v", n, err)
			}
			if _, err := d.GetServingReplica(ctx, "rep_old"); err == nil {
				t.Fatal("old stopped replica still exists")
			}
			if _, err := d.GetServingReplica(ctx, "rep_live"); err != nil {
				t.Fatalf("live replica wrongly pruned: %v", err)
			}
		})
	}
}
