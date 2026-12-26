package gormstore

import (
	"context"
	"encoding/json"
	"errors"
	"time"

	"gorm.io/gorm"

	"calcside/internal/store"
)

type applicationTriggerRow struct {
	ID              string    `gorm:"primaryKey"`
	WorkspaceID     string    `gorm:"column:workspace_id;not null"`
	ApplicationID   string    `gorm:"column:application_id;not null"`
	UserID          string    `gorm:"column:user_id;not null"`
	Name            string    `gorm:"column:name;not null"`
	Provider        string    `gorm:"column:provider;not null"`
	Mode            string    `gorm:"column:mode;not null"`
	Handler         string    `gorm:"column:handler;not null"`
	ConnectionID    string    `gorm:"column:connection_id;not null"`
	Config          string    `gorm:"column:config;not null"`
	EncryptedSecret []byte    `gorm:"column:encrypted_secret"`
	Cursor          string    `gorm:"column:cursor;not null"`
	Enabled         bool      `gorm:"column:enabled;not null"`
	CreatedAt       time.Time `gorm:"column:created_at;not null"`
	UpdatedAt       time.Time `gorm:"column:updated_at;not null"`
}

func (applicationTriggerRow) TableName() string { return "application_triggers" }

func (r applicationTriggerRow) toModel() *store.ApplicationTrigger {
	cfg := json.RawMessage(r.Config)
	if len(cfg) == 0 {
		cfg = json.RawMessage(`{}`)
	}
	var enc []byte
	if len(r.EncryptedSecret) > 0 {
		enc = append([]byte(nil), r.EncryptedSecret...)
	}
	return &store.ApplicationTrigger{
		ID:              r.ID,
		WorkspaceID:     r.WorkspaceID,
		ApplicationID:   r.ApplicationID,
		UserID:          r.UserID,
		Name:            r.Name,
		Provider:        r.Provider,
		Mode:            r.Mode,
		Handler:         r.Handler,
		ConnectionID:    r.ConnectionID,
		Config:          cfg,
		EncryptedSecret: enc,
		Cursor:          r.Cursor,
		Enabled:         r.Enabled,
		CreatedAt:       r.CreatedAt.UTC(),
		UpdatedAt:       r.UpdatedAt.UTC(),
	}
}

type triggerDeliveryRow struct {
	ID            string    `gorm:"primaryKey"`
	TriggerID     string    `gorm:"column:trigger_id;not null"`
	WorkspaceID   string    `gorm:"column:workspace_id;not null"`
	ApplicationID string    `gorm:"column:application_id;not null"`
	DeliveryID    string    `gorm:"column:delivery_id;not null"`
	EventType     string    `gorm:"column:event_type;not null"`
	Status        string    `gorm:"column:status;not null"`
	RunID         string    `gorm:"column:run_id;not null"`
	ErrorMessage  string    `gorm:"column:error_message;not null"`
	CreatedAt     time.Time `gorm:"column:created_at;not null"`
}

func (triggerDeliveryRow) TableName() string { return "trigger_deliveries" }

func (r triggerDeliveryRow) toModel() *store.TriggerDelivery {
	return &store.TriggerDelivery{
		ID:            r.ID,
		TriggerID:     r.TriggerID,
		WorkspaceID:   r.WorkspaceID,
		ApplicationID: r.ApplicationID,
		DeliveryID:    r.DeliveryID,
		EventType:     r.EventType,
		Status:        r.Status,
		RunID:         r.RunID,
		ErrorMessage:  r.ErrorMessage,
		CreatedAt:     r.CreatedAt.UTC(),
	}
}

func (d *sqlDB) CreateApplicationTrigger(ctx context.Context, t *store.ApplicationTrigger) error {
	if t.WorkspaceID == "" || t.ApplicationID == "" {
		return errors.New("application trigger: workspace_id and application_id required")
	}
	return d.workspaceWrite(ctx, t.WorkspaceID, func(tx *sqlDB) error {
		now := time.Now().UTC()
		if t.ID == "" {
			t.ID = store.NewID(store.PrefixTrigger)
		}
		if t.Mode == "" {
			t.Mode = "webhook"
		}
		if t.Handler == "" {
			t.Handler = "main"
		}
		if len(t.Config) == 0 {
			t.Config = json.RawMessage(`{}`)
		}
		t.CreatedAt = now
		t.UpdatedAt = now
		row := applicationTriggerRow{
			ID:              t.ID,
			WorkspaceID:     t.WorkspaceID,
			ApplicationID:   t.ApplicationID,
			UserID:          t.UserID,
			Name:            t.Name,
			Provider:        t.Provider,
			Mode:            t.Mode,
			Handler:         t.Handler,
			ConnectionID:    t.ConnectionID,
			Config:          string(t.Config),
			EncryptedSecret: append([]byte(nil), t.EncryptedSecret...),
			Cursor:          t.Cursor,
			Enabled:         t.Enabled,
			CreatedAt:       now,
			UpdatedAt:       now,
		}
		if err := gorm.G[applicationTriggerRow](tx.g).Create(ctx, &row); err != nil {
			if isConflict(err) {
				return store.ErrConflict
			}
			return err
		}
		return nil
	})
}

func (d *sqlDB) GetApplicationTrigger(ctx context.Context, id string) (*store.ApplicationTrigger, error) {
	row, err := gorm.G[applicationTriggerRow](d.g).Where("id = ?", id).Take(ctx)
	if err != nil {
		return nil, mapNotFound(err)
	}
	return row.toModel(), nil
}

func (d *sqlDB) ListApplicationTriggers(ctx context.Context, workspaceID, applicationID string) ([]*store.ApplicationTrigger, error) {
	q := gorm.G[applicationTriggerRow](d.g).Where("workspace_id = ?", workspaceID)
	if applicationID != "" {
		q = q.Where("application_id = ?", applicationID)
	}
	rows, err := q.Order("created_at ASC").Find(ctx)
	if err != nil {
		return nil, err
	}
	out := make([]*store.ApplicationTrigger, len(rows))
	for i, r := range rows {
		out[i] = r.toModel()
	}
	return out, nil
}

func (d *sqlDB) UpdateApplicationTrigger(ctx context.Context, t *store.ApplicationTrigger) error {
	row, err := gorm.G[applicationTriggerRow](d.g).Where("id = ?", t.ID).Take(ctx)
	if err != nil {
		return mapNotFound(err)
	}
	ws := row.WorkspaceID
	if t.WorkspaceID != "" && t.WorkspaceID != ws {
		return store.ErrNotFound
	}
	return d.workspaceWrite(ctx, ws, func(tx *sqlDB) error {
		now := time.Now().UTC()
		t.UpdatedAt = now
		if len(t.Config) == 0 {
			t.Config = json.RawMessage(`{}`)
		}
		res := tx.g.WithContext(ctx).Model(&applicationTriggerRow{}).
			Where("id = ? AND workspace_id = ?", t.ID, ws).
			Updates(map[string]any{
				"name":             t.Name,
				"handler":          t.Handler,
				"connection_id":    t.ConnectionID,
				"config":           string(t.Config),
				"encrypted_secret": append([]byte(nil), t.EncryptedSecret...),
				"cursor":           t.Cursor,
				"enabled":          t.Enabled,
				"updated_at":       now,
			})
		if res.Error != nil {
			if isConflict(res.Error) {
				return store.ErrConflict
			}
			return res.Error
		}
		if res.RowsAffected == 0 {
			return store.ErrNotFound
		}
		return nil
	})
}

func (d *sqlDB) DeleteApplicationTrigger(ctx context.Context, id string) error {
	row, err := gorm.G[applicationTriggerRow](d.g).Where("id = ?", id).Take(ctx)
	if errors.Is(err, gorm.ErrRecordNotFound) {
		return nil
	}
	if err != nil {
		return err
	}
	return d.workspaceWrite(ctx, row.WorkspaceID, func(tx *sqlDB) error {
		_, _ = gorm.G[triggerDeliveryRow](tx.g).Where("trigger_id = ?", id).Delete(ctx)
		_, err := gorm.G[applicationTriggerRow](tx.g).Where("id = ?", id).Delete(ctx)
		return err
	})
}

func (d *sqlDB) RecordTriggerDelivery(ctx context.Context, del *store.TriggerDelivery) error {
	now := time.Now().UTC()
	if del.ID == "" {
		del.ID = store.NewID(store.PrefixDelivery)
	}
	del.CreatedAt = now
	row := triggerDeliveryRow{
		ID:            del.ID,
		TriggerID:     del.TriggerID,
		WorkspaceID:   del.WorkspaceID,
		ApplicationID: del.ApplicationID,
		DeliveryID:    del.DeliveryID,
		EventType:     del.EventType,
		Status:        del.Status,
		RunID:         del.RunID,
		ErrorMessage:  del.ErrorMessage,
		CreatedAt:     now,
	}
	if err := gorm.G[triggerDeliveryRow](d.g).Create(ctx, &row); err != nil {
		if isConflict(err) {
			return store.ErrConflict
		}
		return err
	}
	return nil
}

func (d *sqlDB) UpdateTriggerDelivery(ctx context.Context, id, status, runID, errMsg string) error {
	res := d.g.WithContext(ctx).Model(&triggerDeliveryRow{}).
		Where("id = ?", id).
		Updates(map[string]any{
			"status":        status,
			"run_id":        runID,
			"error_message": errMsg,
		})
	return res.Error
}

func (d *sqlDB) ListTriggerDeliveries(ctx context.Context, triggerID string, limit int) ([]*store.TriggerDelivery, error) {
	if limit <= 0 || limit > 200 {
		limit = 50
	}
	rows, err := gorm.G[triggerDeliveryRow](d.g).
		Where("trigger_id = ?", triggerID).
		Order("created_at DESC").
		Limit(limit).
		Find(ctx)
	if err != nil {
		return nil, err
	}
	out := make([]*store.TriggerDelivery, len(rows))
	for i, r := range rows {
		out[i] = r.toModel()
	}
	return out, nil
}
