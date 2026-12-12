package gormstore

import (
	"context"
	"fmt"

	"calcside/internal/store"
)

// LocateTenantResource resolves ONLY the owning workspace ID and resource kind
// for a legacy opaque resource ID. It selects only `workspace_id` and never
// loads specs, files, ciphertexts, secrets, code, or object bytes.
func (d *sqlDB) LocateTenantResource(ctx context.Context, kind store.TenantResourceKind, id string) (store.TenantLocation, error) {
	if id == "" {
		return store.TenantLocation{}, store.ErrNotFound
	}
	var row struct {
		WorkspaceID string `gorm:"column:workspace_id"`
	}
	var err error
	q := d.g.WithContext(ctx)
	switch kind {
	case store.ResourceInstance:
		err = q.Table("instances").Select("workspace_id").Where("id = ?", id).Take(&row).Error
	case store.ResourceExecution:
		err = q.Table("executions").Select("workspace_id").Where("id = ?", id).Take(&row).Error
		if err == nil && row.WorkspaceID == "" {
			err = q.Table("executions").
				Select("instances.workspace_id AS workspace_id").
				Joins("JOIN instances ON instances.id = executions.instance_id").
				Where("executions.id = ?", id).Take(&row).Error
		}
	case store.ResourcePolicy:
		err = q.Table("policies").Select("workspace_id").Where("id = ?", id).Take(&row).Error
	case store.ResourceLLMProvider:
		err = q.Table("llm_providers").Select("workspace_id").Where("id = ?", id).Take(&row).Error
	case store.ResourceSecret:
		err = q.Table("secrets").Select("workspace_id").Where("id = ?", id).Take(&row).Error
	case store.ResourceAPIKey:
		err = q.Table("api_keys").Select("workspace_id").Where("id = ?", id).Take(&row).Error
	case store.ResourceApplication:
		err = q.Table("applications").Select("workspace_id").Where("id = ? AND deleted_at IS NULL", id).Take(&row).Error
	case store.ResourceRun:
		err = q.Table("runs").Select("workspace_id").Where("id = ?", id).Take(&row).Error
	case store.ResourceInterrupt:
		err = q.Table("interrupts").Select("workspace_id").Where("id = ?", id).Take(&row).Error
	case store.ResourceModule:
		err = q.Table("modules").Select("workspace_id").Where("id = ?", id).Take(&row).Error
	default:
		return store.TenantLocation{}, fmt.Errorf("gormstore: unknown tenant resource kind %q", kind)
	}
	if err != nil {
		return store.TenantLocation{}, mapNotFound(err)
	}
	if row.WorkspaceID == "" {
		return store.TenantLocation{}, store.ErrNotFound
	}
	return store.TenantLocation{
		WorkspaceID: row.WorkspaceID,
		Kind:        kind,
	}, nil
}
