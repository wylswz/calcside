// Package retention periodically prunes expired sessions and terminal
// high-churn operational rows according to operator-configured retention TTLs.
package retention

import (
	"context"
	"fmt"
	"log/slog"
	"sync"
	"time"

	"calcside/internal/store"
)

// Policy configures automated retention pruning. Zero for an individual TTL
// disables pruning for that table; zero Interval disables the background loop.
type Policy struct {
	Interval           time.Duration
	BatchSize          int
	SessionGrace       time.Duration
	ExecutionTTL       time.Duration
	AuditTTL           time.Duration
	InstanceTTL        time.Duration
	RunTTL             time.Duration
	InterruptTTL       time.Duration
	ServingHistoryTTL  time.Duration
	WorkspaceChangeTTL time.Duration
}

// DefaultPolicy returns enterprise-safe retention defaults.
func DefaultPolicy() Policy {
	return Policy{
		Interval:           15 * time.Minute,
		BatchSize:          500,
		SessionGrace:       1 * time.Hour,
		ExecutionTTL:       30 * 24 * time.Hour,
		AuditTTL:           90 * 24 * time.Hour,
		InstanceTTL:        30 * 24 * time.Hour,
		RunTTL:             30 * 24 * time.Hour,
		InterruptTTL:       30 * 24 * time.Hour,
		ServingHistoryTTL:  7 * 24 * time.Hour,
		WorkspaceChangeTTL: 90 * 24 * time.Hour,
	}
}

// Validate rejects negative durations or batch sizes.
func (p Policy) Validate() error {
	if p.Interval < 0 {
		return fmt.Errorf("retention: interval must be non-negative")
	}
	if p.BatchSize < 0 {
		return fmt.Errorf("retention: batch size must be non-negative")
	}
	for name, d := range map[string]time.Duration{
		"session_grace":        p.SessionGrace,
		"execution_ttl":        p.ExecutionTTL,
		"audit_ttl":            p.AuditTTL,
		"instance_ttl":         p.InstanceTTL,
		"run_ttl":              p.RunTTL,
		"interrupt_ttl":        p.InterruptTTL,
		"serving_history_ttl":  p.ServingHistoryTTL,
		"workspace_change_ttl": p.WorkspaceChangeTTL,
	} {
		if d < 0 {
			return fmt.Errorf("retention: %s must be non-negative", name)
		}
	}
	return nil
}

// Stats reports rows pruned in one pass.
type Stats struct {
	Sessions         int
	Executions       int
	AuditEvents      int
	Instances        int
	Runs             int
	Interrupts       int
	ServingReplicas  int
	WorkspaceChanges int
}

// Total returns total rows removed across all tables in the pass.
func (s Stats) Total() int {
	return s.Sessions + s.Executions + s.AuditEvents + s.Instances +
		s.Runs + s.Interrupts + s.ServingReplicas + s.WorkspaceChanges
}

// Worker runs bounded retention passes on a schedule.
type Worker struct {
	st     store.RetentionStore
	policy Policy
	now    func() time.Time

	mu     sync.Mutex
	cancel context.CancelFunc
	done   chan struct{}
}

// New constructs a retention worker.
func New(st store.RetentionStore, policy Policy) *Worker {
	if policy.BatchSize <= 0 {
		policy.BatchSize = 500
	}
	return &Worker{
		st:     st,
		policy: policy,
		now:    func() time.Time { return time.Now().UTC() },
	}
}

// RunOnce executes one bounded pruning pass across all configured tables.
func (w *Worker) RunOnce(ctx context.Context) (Stats, error) {
	var stats Stats
	if w == nil || w.st == nil {
		return stats, nil
	}
	now := w.now().UTC()
	limit := w.policy.BatchSize
	var firstErr error
	recordErr := func(table string, err error) {
		if err == nil {
			return
		}
		if firstErr == nil {
			firstErr = fmt.Errorf("retention prune %s: %w", table, err)
		}
		slog.Error("retention prune failed", "table", table, "err", err)
	}

	if w.policy.SessionGrace > 0 {
		n, err := w.st.PruneExpiredSessions(ctx, now.Add(-w.policy.SessionGrace), limit)
		stats.Sessions = n
		recordErr("sessions", err)
	}
	if w.policy.ExecutionTTL > 0 {
		n, err := w.st.PruneExecutions(ctx, now.Add(-w.policy.ExecutionTTL), limit)
		stats.Executions = n
		recordErr("executions", err)
	}
	if w.policy.AuditTTL > 0 {
		n, err := w.st.PruneAuditEvents(ctx, now.Add(-w.policy.AuditTTL), limit)
		stats.AuditEvents = n
		recordErr("audit_events", err)
	}
	if w.policy.InstanceTTL > 0 {
		n, err := w.st.PruneTerminalInstances(ctx, now.Add(-w.policy.InstanceTTL), limit)
		stats.Instances = n
		recordErr("instances", err)
	}
	if w.policy.RunTTL > 0 {
		n, err := w.st.PruneTerminalRuns(ctx, now.Add(-w.policy.RunTTL), limit)
		stats.Runs = n
		recordErr("runs", err)
	}
	if w.policy.InterruptTTL > 0 {
		n, err := w.st.PruneTerminalInterrupts(ctx, now.Add(-w.policy.InterruptTTL), limit)
		stats.Interrupts = n
		recordErr("interrupts", err)
	}
	if w.policy.ServingHistoryTTL > 0 {
		n, err := w.st.PruneExpiredServingReplicas(ctx, now.Add(-w.policy.ServingHistoryTTL), limit)
		stats.ServingReplicas = n
		recordErr("serving_replicas", err)
	}
	if w.policy.WorkspaceChangeTTL > 0 {
		n, err := w.st.PruneWorkspaceChanges(ctx, now.Add(-w.policy.WorkspaceChangeTTL), limit)
		stats.WorkspaceChanges = n
		recordErr("workspace_changes", err)
	}
	return stats, firstErr
}

// Start launches the periodic pruning loop if Interval > 0.
func (w *Worker) Start(parent context.Context) {
	if w == nil || w.policy.Interval <= 0 {
		return
	}
	w.mu.Lock()
	defer w.mu.Unlock()
	if w.cancel != nil {
		return
	}
	ctx, cancel := context.WithCancel(parent)
	done := make(chan struct{})
	w.cancel = cancel
	w.done = done
	go func() {
		defer close(done)
		t := time.NewTicker(w.policy.Interval)
		defer t.Stop()
		for {
			select {
			case <-t.C:
				stats, err := w.RunOnce(ctx)
				if err == nil && stats.Total() > 0 {
					slog.Info("retention pruned rows",
						"sessions", stats.Sessions,
						"executions", stats.Executions,
						"audit_events", stats.AuditEvents,
						"instances", stats.Instances,
						"runs", stats.Runs,
						"interrupts", stats.Interrupts,
						"serving_replicas", stats.ServingReplicas,
						"workspace_changes", stats.WorkspaceChanges,
					)
				}
			case <-ctx.Done():
				return
			}
		}
	}()
}

// Stop cancels the background loop and waits for any in-flight pass to exit.
func (w *Worker) Stop() {
	if w == nil {
		return
	}
	w.mu.Lock()
	cancel := w.cancel
	done := w.done
	w.cancel = nil
	w.done = nil
	w.mu.Unlock()
	if cancel != nil {
		cancel()
	}
	if done != nil {
		<-done
	}
}
