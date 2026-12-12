package store

import (
	"context"
	"time"
)

// RetentionStore defines bounded batch-pruning operations for high-churn
// operational tables. Every method MUST delete at most limit expired or
// terminal rows per call and NEVER delete active sessions, running/restorable
// instances, active runs, open/dispatched interrupts, or live serving leases.
type RetentionStore interface {
	PruneExpiredSessions(ctx context.Context, before time.Time, limit int) (int, error)
	PruneExecutions(ctx context.Context, before time.Time, limit int) (int, error)
	PruneAuditEvents(ctx context.Context, before time.Time, limit int) (int, error)
	PruneTerminalInstances(ctx context.Context, before time.Time, limit int) (int, error)
	PruneTerminalRuns(ctx context.Context, before time.Time, limit int) (int, error)
	PruneTerminalInterrupts(ctx context.Context, before time.Time, limit int) (int, error)
	PruneExpiredServingReplicas(ctx context.Context, before time.Time, limit int) (int, error)
	PruneWorkspaceChanges(ctx context.Context, before time.Time, limit int) (int, error)
}
