package retention

import (
	"context"
	"testing"
	"time"
)

type fakeRetentionStore struct {
	calls map[string]time.Time
}

func (f *fakeRetentionStore) record(name string, before time.Time) (int, error) {
	if f.calls == nil {
		f.calls = map[string]time.Time{}
	}
	f.calls[name] = before
	return 1, nil
}

func (f *fakeRetentionStore) PruneExpiredSessions(_ context.Context, before time.Time, _ int) (int, error) {
	return f.record("sessions", before)
}
func (f *fakeRetentionStore) PruneExecutions(_ context.Context, before time.Time, _ int) (int, error) {
	return f.record("executions", before)
}
func (f *fakeRetentionStore) PruneAuditEvents(_ context.Context, before time.Time, _ int) (int, error) {
	return f.record("audit_events", before)
}
func (f *fakeRetentionStore) PruneTerminalInstances(_ context.Context, before time.Time, _ int) (int, error) {
	return f.record("instances", before)
}
func (f *fakeRetentionStore) PruneTerminalRuns(_ context.Context, before time.Time, _ int) (int, error) {
	return f.record("runs", before)
}
func (f *fakeRetentionStore) PruneTerminalInterrupts(_ context.Context, before time.Time, _ int) (int, error) {
	return f.record("interrupts", before)
}
func (f *fakeRetentionStore) PruneExpiredServingReplicas(_ context.Context, before time.Time, _ int) (int, error) {
	return f.record("serving_replicas", before)
}
func (f *fakeRetentionStore) PruneWorkspaceChanges(_ context.Context, before time.Time, _ int) (int, error) {
	return f.record("workspace_changes", before)
}

func TestWorkerRunOnceRespectsConfiguredTTLs(t *testing.T) {
	st := &fakeRetentionStore{}
	p := DefaultPolicy()
	p.AuditTTL = 0 // disabled
	w := New(st, p)
	fixed := time.Date(2026, 12, 12, 10, 0, 0, 0, time.UTC)
	w.now = func() time.Time { return fixed }

	stats, err := w.RunOnce(t.Context())
	if err != nil {
		t.Fatalf("RunOnce: %v", err)
	}
	if stats.Total() != 7 || stats.AuditEvents != 0 {
		t.Fatalf("stats = %+v, want 7 tables pruned and audit disabled", stats)
	}
	if got := st.calls["sessions"]; !got.Equal(fixed.Add(-p.SessionGrace)) {
		t.Fatalf("sessions cutoff = %v, want %v", got, fixed.Add(-p.SessionGrace))
	}
	if _, ok := st.calls["audit_events"]; ok {
		t.Fatal("disabled audit pruning should not run")
	}
}
