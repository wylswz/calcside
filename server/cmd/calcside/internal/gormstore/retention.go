package gormstore

import (
	"context"
	"time"

	"gorm.io/gorm"

	"calcside/internal/store"
	"calcside/internal/types"
)

const defaultPruneBatchLimit = 500

func normalizePruneLimit(limit int) int {
	if limit <= 0 {
		return defaultPruneBatchLimit
	}
	if limit > 5000 {
		return 5000
	}
	return limit
}

func (d *sqlDB) PruneExpiredSessions(ctx context.Context, before time.Time, limit int) (int, error) {
	limit = normalizePruneLimit(limit)
	cutoff := before.UTC()
	var hashes []string
	if err := d.g.WithContext(ctx).Model(&sessionRow{}).
		Where("expires_at <= ?", cutoff).
		Order("expires_at ASC").
		Limit(limit).
		Pluck("hash", &hashes).Error; err != nil {
		return 0, err
	}
	if len(hashes) == 0 {
		return 0, nil
	}
	res := d.g.WithContext(ctx).Where("hash IN ?", hashes).Delete(&sessionRow{})
	return int(res.RowsAffected), res.Error
}

func (d *sqlDB) PruneExecutions(ctx context.Context, before time.Time, limit int) (int, error) {
	limit = normalizePruneLimit(limit)
	cutoff := before.UTC()
	var ids []string
	if err := d.g.WithContext(ctx).Model(&execRow{}).
		Where("created_at <= ?", cutoff).
		Order("created_at ASC").
		Limit(limit).
		Pluck("id", &ids).Error; err != nil {
		return 0, err
	}
	if len(ids) == 0 {
		return 0, nil
	}
	res := d.g.WithContext(ctx).Where("id IN ?", ids).Delete(&execRow{})
	return int(res.RowsAffected), res.Error
}

func (d *sqlDB) PruneAuditEvents(ctx context.Context, before time.Time, limit int) (int, error) {
	limit = normalizePruneLimit(limit)
	cutoff := before.UTC()
	var ids []string
	if err := d.g.WithContext(ctx).Model(&auditRow{}).
		Where("ts <= ?", cutoff).
		Order("ts ASC").
		Limit(limit).
		Pluck("id", &ids).Error; err != nil {
		return 0, err
	}
	if len(ids) == 0 {
		return 0, nil
	}
	res := d.g.WithContext(ctx).Where("id IN ?", ids).Delete(&auditRow{})
	return int(res.RowsAffected), res.Error
}

func (d *sqlDB) PruneTerminalInstances(ctx context.Context, before time.Time, limit int) (int, error) {
	limit = normalizePruneLimit(limit)
	cutoff := before.UTC()
	terminalStatuses := []string{string(types.InstanceDeleted), string(types.InstanceExpired)}
	var ids []string
	if err := d.g.WithContext(ctx).Model(&instanceRow{}).
		Where("status IN ? AND ended_at IS NOT NULL AND ended_at <= ?", terminalStatuses, cutoff).
		Order("ended_at ASC").
		Limit(limit).
		Pluck("id", &ids).Error; err != nil {
		return 0, err
	}
	if len(ids) == 0 {
		return 0, nil
	}
	var deleted int
	err := d.g.WithContext(ctx).Transaction(func(tx *gorm.DB) error {
		if err := tx.Where("instance_id IN ?", ids).Delete(&notebookSectionRow{}).Error; err != nil {
			return err
		}
		if err := tx.Where("instance_id IN ?", ids).Delete(&shareRow{}).Error; err != nil {
			return err
		}
		res := tx.Where("id IN ? AND status IN ?", ids, terminalStatuses).Delete(&instanceRow{})
		deleted = int(res.RowsAffected)
		return res.Error
	})
	return deleted, err
}

func (d *sqlDB) PruneTerminalRuns(ctx context.Context, before time.Time, limit int) (int, error) {
	limit = normalizePruneLimit(limit)
	cutoff := before.UTC()
	terminalStatuses := []string{
		store.RunSucceeded,
		store.RunFailed,
		store.RunExpired,
		store.RunCancelled,
		store.RunUnknown,
	}
	var ids []string
	if err := d.g.WithContext(ctx).Model(&runRow{}).
		Where("status IN ? AND ended_at IS NOT NULL AND ended_at <= ?", terminalStatuses, cutoff).
		Order("ended_at ASC").
		Limit(limit).
		Pluck("id", &ids).Error; err != nil {
		return 0, err
	}
	if len(ids) == 0 {
		return 0, nil
	}
	var deleted int
	err := d.g.WithContext(ctx).Transaction(func(tx *gorm.DB) error {
		if err := tx.Where("run_id IN ?", ids).Delete(&runStepRow{}).Error; err != nil {
			return err
		}
		res := tx.Where("id IN ? AND status IN ?", ids, terminalStatuses).Delete(&runRow{})
		deleted = int(res.RowsAffected)
		return res.Error
	})
	return deleted, err
}

func (d *sqlDB) PruneTerminalInterrupts(ctx context.Context, before time.Time, limit int) (int, error) {
	limit = normalizePruneLimit(limit)
	cutoff := before.UTC()
	terminalStatuses := []string{
		store.InterruptResolved,
		store.InterruptExpired,
		store.InterruptCancelled,
	}
	var ids []string
	if err := d.g.WithContext(ctx).Model(&interruptRow{}).
		Where("status IN ? AND dispatch_state IN ? AND updated_at <= ?",
			terminalStatuses, []string{"", store.DispatchDone}, cutoff).
		Order("updated_at ASC").
		Limit(limit).
		Pluck("id", &ids).Error; err != nil {
		return 0, err
	}
	if len(ids) == 0 {
		return 0, nil
	}
	res := d.g.WithContext(ctx).
		Where("id IN ? AND status IN ? AND dispatch_state IN ?", ids, terminalStatuses, []string{"", store.DispatchDone}).
		Delete(&interruptRow{})
	return int(res.RowsAffected), res.Error
}

func (d *sqlDB) PruneExpiredServingReplicas(ctx context.Context, before time.Time, limit int) (int, error) {
	limit = normalizePruneLimit(limit)
	cutoff := before.UTC()
	terminalStates := []string{store.ServingReplicaFailed, store.ServingReplicaStopped}
	var ids []string
	if err := d.g.WithContext(ctx).Model(&servingReplicaRow{}).
		Where("((state IN ? AND updated_at <= ?) OR lease_until <= ?)", terminalStates, cutoff, cutoff).
		Where("id NOT IN (SELECT active_replica_id FROM persistent_instances WHERE active_replica_id <> '')").
		Order("lease_until ASC").
		Limit(limit).
		Pluck("id", &ids).Error; err != nil {
		return 0, err
	}
	if len(ids) == 0 {
		return 0, nil
	}
	res := d.g.WithContext(ctx).Where("id IN ?", ids).Delete(&servingReplicaRow{})
	return int(res.RowsAffected), res.Error
}

func (d *sqlDB) PruneWorkspaceChanges(ctx context.Context, before time.Time, limit int) (int, error) {
	limit = normalizePruneLimit(limit)
	cutoff := before.UTC()
	var ids []string
	if err := d.g.WithContext(ctx).Model(&changeRow{}).
		Where("created_at <= ?", cutoff).
		Order("created_at ASC").
		Limit(limit).
		Pluck("id", &ids).Error; err != nil {
		return 0, err
	}
	if len(ids) == 0 {
		return 0, nil
	}
	res := d.g.WithContext(ctx).Where("id IN ?", ids).Delete(&changeRow{})
	return int(res.RowsAffected), res.Error
}
