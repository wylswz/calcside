package gormstore

import (
	"context"
	"errors"
	"time"

	"gorm.io/gorm"

	"calcside/internal/store"
)

type resourceGrantRow struct {
	ID           string    `gorm:"primaryKey"`
	WorkspaceID  string    `gorm:"column:workspace_id"`
	ResourceType string    `gorm:"column:resource_type"`
	ResourceID   string    `gorm:"column:resource_id"`
	Relation     string    `gorm:"column:relation"`
	SubjectID    string    `gorm:"column:subject_id"`
	GrantedBy    string    `gorm:"column:granted_by"`
	CreatedAt    time.Time `gorm:"column:created_at"`
}

func (resourceGrantRow) TableName() string { return "resource_grants" }

func (r resourceGrantRow) toStore() *store.ResourceGrant {
	return &store.ResourceGrant{
		ID:           r.ID,
		WorkspaceID:  r.WorkspaceID,
		ResourceType: r.ResourceType,
		ResourceID:   r.ResourceID,
		Relation:     r.Relation,
		SubjectID:    r.SubjectID,
		GrantedBy:    r.GrantedBy,
		CreatedAt:    r.CreatedAt,
	}
}

func (d *sqlDB) CreateResourceGrant(ctx context.Context, g *store.ResourceGrant) error {
	row := resourceGrantRow{
		ID:           g.ID,
		WorkspaceID:  g.WorkspaceID,
		ResourceType: g.ResourceType,
		ResourceID:   g.ResourceID,
		Relation:     g.Relation,
		SubjectID:    g.SubjectID,
		GrantedBy:    g.GrantedBy,
		CreatedAt:    g.CreatedAt,
	}
	if err := d.g.WithContext(ctx).Create(&row).Error; err != nil {
		if isConflict(err) {
			return store.ErrConflict
		}
		return err
	}
	return nil
}

func (d *sqlDB) GetResourceGrant(ctx context.Context, id string) (*store.ResourceGrant, error) {
	var row resourceGrantRow
	if err := d.g.WithContext(ctx).First(&row, "id = ?", id).Error; err != nil {
		if errors.Is(err, gorm.ErrRecordNotFound) {
			return nil, store.ErrNotFound
		}
		return nil, err
	}
	return row.toStore(), nil
}

func (d *sqlDB) ListWorkspaceResourceGrants(ctx context.Context, workspaceID string) ([]*store.ResourceGrant, error) {
	var rows []resourceGrantRow
	if err := d.g.WithContext(ctx).
		Where("workspace_id = ?", workspaceID).
		Order("created_at DESC").
		Find(&rows).Error; err != nil {
		return nil, err
	}
	out := make([]*store.ResourceGrant, len(rows))
	for i := range rows {
		out[i] = rows[i].toStore()
	}
	return out, nil
}

func (d *sqlDB) ListResourceGrantsByResource(ctx context.Context, resourceType, resourceID string) ([]*store.ResourceGrant, error) {
	var rows []resourceGrantRow
	if err := d.g.WithContext(ctx).
		Where("resource_type = ? AND resource_id = ?", resourceType, resourceID).
		Find(&rows).Error; err != nil {
		return nil, err
	}
	out := make([]*store.ResourceGrant, len(rows))
	for i := range rows {
		out[i] = rows[i].toStore()
	}
	return out, nil
}

func (d *sqlDB) ListSubjectResourceGrants(ctx context.Context, subjectID, resourceType string) ([]*store.ResourceGrant, error) {
	q := d.g.WithContext(ctx).Where("subject_id = ?", subjectID)
	if resourceType != "" {
		q = q.Where("resource_type = ?", resourceType)
	}
	var rows []resourceGrantRow
	if err := q.Find(&rows).Error; err != nil {
		return nil, err
	}
	out := make([]*store.ResourceGrant, len(rows))
	for i := range rows {
		out[i] = rows[i].toStore()
	}
	return out, nil
}

func (d *sqlDB) DeleteResourceGrant(ctx context.Context, id string) error {
	res := d.g.WithContext(ctx).Delete(&resourceGrantRow{}, "id = ?", id)
	if res.Error != nil {
		return res.Error
	}
	if res.RowsAffected == 0 {
		return store.ErrNotFound
	}
	return nil
}
