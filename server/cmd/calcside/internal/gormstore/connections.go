package gormstore

import (
	"context"
	"encoding/json"
	"errors"
	"time"

	"gorm.io/gorm"

	"calcside/internal/store"
)

type extensionConnectionRow struct {
	ID               string    `gorm:"primaryKey"`
	WorkspaceID      string    `gorm:"column:workspace_id;not null"`
	UserID           string    `gorm:"column:user_id;not null"`
	Name             string    `gorm:"column:name;not null"`
	ExtensionFamily  string    `gorm:"column:extension_family;not null"`
	Source           string    `gorm:"column:source;not null"`
	Sum              string    `gorm:"column:sum;not null"`
	AuthType         string    `gorm:"column:auth_type;not null"`
	Config           string    `gorm:"column:config;not null"`
	EncryptedSecrets []byte    `gorm:"column:encrypted_secrets"`
	SecretFields     string    `gorm:"column:secret_fields;not null"`
	AllowedDomains   string    `gorm:"column:allowed_domains;not null"`
	CreatedAt        time.Time `gorm:"column:created_at;not null"`
	UpdatedAt        time.Time `gorm:"column:updated_at;not null"`
}

func (extensionConnectionRow) TableName() string { return "extension_connections" }

func (r extensionConnectionRow) toModel() *store.ExtensionConnection {
	var fields, domains []string
	_ = json.Unmarshal([]byte(r.SecretFields), &fields)
	_ = json.Unmarshal([]byte(r.AllowedDomains), &domains)
	if fields == nil {
		fields = []string{}
	}
	if domains == nil {
		domains = []string{}
	}
	cfg := json.RawMessage(r.Config)
	if len(cfg) == 0 {
		cfg = json.RawMessage(`{}`)
	}
	var enc []byte
	if len(r.EncryptedSecrets) > 0 {
		enc = append([]byte(nil), r.EncryptedSecrets...)
	}
	return &store.ExtensionConnection{
		ID:               r.ID,
		WorkspaceID:      r.WorkspaceID,
		UserID:           r.UserID,
		Name:             r.Name,
		ExtensionFamily:  r.ExtensionFamily,
		Source:           r.Source,
		Sum:              r.Sum,
		AuthType:         r.AuthType,
		Config:           cfg,
		EncryptedSecrets: enc,
		SecretFields:     fields,
		AllowedDomains:   domains,
		CreatedAt:        r.CreatedAt.UTC(),
		UpdatedAt:        r.UpdatedAt.UTC(),
	}
}

func (d *sqlDB) CreateExtensionConnection(ctx context.Context, c *store.ExtensionConnection) error {
	if c.WorkspaceID == "" {
		return errors.New("extension connection: workspace_id required")
	}
	return d.workspaceWrite(ctx, c.WorkspaceID, func(tx *sqlDB) error {
		now := time.Now().UTC()
		if c.ID == "" {
			c.ID = store.NewID(store.PrefixConnection)
		}
		if c.AuthType == "" {
			c.AuthType = "static"
		}
		if len(c.Config) == 0 {
			c.Config = json.RawMessage(`{}`)
		}
		c.CreatedAt = now
		c.UpdatedAt = now
		fieldsJSON, _ := json.Marshal(nonNilSlice(c.SecretFields))
		domainsJSON, _ := json.Marshal(nonNilSlice(c.AllowedDomains))
		row := extensionConnectionRow{
			ID:               c.ID,
			WorkspaceID:      c.WorkspaceID,
			UserID:           c.UserID,
			Name:             c.Name,
			ExtensionFamily:  c.ExtensionFamily,
			Source:           c.Source,
			Sum:              c.Sum,
			AuthType:         c.AuthType,
			Config:           string(c.Config),
			EncryptedSecrets: append([]byte(nil), c.EncryptedSecrets...),
			SecretFields:     string(fieldsJSON),
			AllowedDomains:   string(domainsJSON),
			CreatedAt:        now,
			UpdatedAt:        now,
		}
		if err := gorm.G[extensionConnectionRow](tx.g).Create(ctx, &row); err != nil {
			if isConflict(err) {
				return store.ErrConflict
			}
			return err
		}
		return nil
	})
}

func (d *sqlDB) GetExtensionConnection(ctx context.Context, id string) (*store.ExtensionConnection, error) {
	row, err := gorm.G[extensionConnectionRow](d.g).Where("id = ?", id).Take(ctx)
	if err != nil {
		return nil, mapNotFound(err)
	}
	return row.toModel(), nil
}

func (d *sqlDB) GetExtensionConnectionByName(ctx context.Context, workspaceID, name string) (*store.ExtensionConnection, error) {
	row, err := gorm.G[extensionConnectionRow](d.g).Where("workspace_id = ? AND name = ?", workspaceID, name).Take(ctx)
	if err != nil {
		return nil, mapNotFound(err)
	}
	return row.toModel(), nil
}

func (d *sqlDB) ListExtensionConnections(ctx context.Context, workspaceID, extensionFamily string) ([]*store.ExtensionConnection, error) {
	q := gorm.G[extensionConnectionRow](d.g).Where("workspace_id = ?", workspaceID)
	if extensionFamily != "" {
		q = q.Where("extension_family = ?", extensionFamily)
	}
	rows, err := q.Order("extension_family ASC, name ASC").Find(ctx)
	if err != nil {
		return nil, err
	}
	out := make([]*store.ExtensionConnection, len(rows))
	for i, r := range rows {
		out[i] = r.toModel()
	}
	return out, nil
}

func (d *sqlDB) UpdateExtensionConnection(ctx context.Context, c *store.ExtensionConnection) error {
	row, err := gorm.G[extensionConnectionRow](d.g).Where("id = ?", c.ID).Take(ctx)
	if err != nil {
		return mapNotFound(err)
	}
	ws := row.WorkspaceID
	if c.WorkspaceID != "" && c.WorkspaceID != ws {
		return store.ErrNotFound
	}
	return d.workspaceWrite(ctx, ws, func(tx *sqlDB) error {
		now := time.Now().UTC()
		c.UpdatedAt = now
		if len(c.Config) == 0 {
			c.Config = json.RawMessage(`{}`)
		}
		fieldsJSON, _ := json.Marshal(nonNilSlice(c.SecretFields))
		domainsJSON, _ := json.Marshal(nonNilSlice(c.AllowedDomains))
		res := tx.g.WithContext(ctx).Model(&extensionConnectionRow{}).
			Where("id = ? AND workspace_id = ?", c.ID, ws).
			Updates(map[string]any{
				"name":              c.Name,
				"extension_family":  c.ExtensionFamily,
				"source":            c.Source,
				"sum":               c.Sum,
				"auth_type":         c.AuthType,
				"config":            string(c.Config),
				"encrypted_secrets": append([]byte(nil), c.EncryptedSecrets...),
				"secret_fields":     string(fieldsJSON),
				"allowed_domains":   string(domainsJSON),
				"updated_at":        now,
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

func (d *sqlDB) DeleteExtensionConnection(ctx context.Context, id string) error {
	row, err := gorm.G[extensionConnectionRow](d.g).Where("id = ?", id).Take(ctx)
	if errors.Is(err, gorm.ErrRecordNotFound) {
		return nil
	}
	if err != nil {
		return err
	}
	return d.workspaceWrite(ctx, row.WorkspaceID, func(tx *sqlDB) error {
		_, err := gorm.G[extensionConnectionRow](tx.g).Where("id = ?", id).Delete(ctx)
		return err
	})
}

func nonNilSlice(in []string) []string {
	if in == nil {
		return []string{}
	}
	return in
}
