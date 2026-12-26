package gormstore

import (
	"context"
	"encoding/json"
	"errors"
	"time"

	"gorm.io/gorm"
	"gorm.io/gorm/clause"

	"calcside/internal/store"
)

type environmentRow struct {
	ID                 string    `gorm:"primaryKey"`
	WorkspaceID        string    `gorm:"column:workspace_id"`
	Name               string    `gorm:"column:name"`
	Kind               string    `gorm:"column:kind"`
	Description        string    `gorm:"column:description"`
	EnvVars            string    `gorm:"column:env_vars"`
	ConnectionBindings string    `gorm:"column:connection_bindings"`
	Policies           string    `gorm:"column:policies"`
	AllowedEngineSizes string    `gorm:"column:allowed_engine_sizes"`
	DefaultEngineSize  string    `gorm:"column:default_engine_size"`
	CreatedAt          time.Time `gorm:"column:created_at"`
	UpdatedAt          time.Time `gorm:"column:updated_at"`
}

func (environmentRow) TableName() string { return "environments" }

func toEnvironmentRow(e *store.Environment) environmentRow {
	envVarsJSON := "{}"
	if len(e.EnvVars) > 0 {
		if b, err := json.Marshal(e.EnvVars); err == nil {
			envVarsJSON = string(b)
		}
	}
	connJSON := "{}"
	if len(e.ConnectionBindings) > 0 {
		if b, err := json.Marshal(e.ConnectionBindings); err == nil {
			connJSON = string(b)
		}
	}
	polJSON := "[]"
	if len(e.Policies) > 0 {
		if b, err := json.Marshal(e.Policies); err == nil {
			polJSON = string(b)
		}
	}
	sizesJSON := `["xs","s","m"]`
	if len(e.AllowedEngineSizes) > 0 {
		if b, err := json.Marshal(e.AllowedEngineSizes); err == nil {
			sizesJSON = string(b)
		}
	}
	return environmentRow{
		ID:                 e.ID,
		WorkspaceID:        e.WorkspaceID,
		Name:               e.Name,
		Kind:               string(e.Kind),
		Description:        e.Description,
		EnvVars:            envVarsJSON,
		ConnectionBindings: connJSON,
		Policies:           polJSON,
		AllowedEngineSizes: sizesJSON,
		DefaultEngineSize:  e.DefaultEngineSize,
		CreatedAt:          e.CreatedAt,
		UpdatedAt:          e.UpdatedAt,
	}
}

func (r environmentRow) toStore() *store.Environment {
	envVars := map[string]string{}
	_ = json.Unmarshal([]byte(r.EnvVars), &envVars)
	conns := map[string]string{}
	_ = json.Unmarshal([]byte(r.ConnectionBindings), &conns)
	pols := []string{}
	_ = json.Unmarshal([]byte(r.Policies), &pols)
	sizes := []string{}
	_ = json.Unmarshal([]byte(r.AllowedEngineSizes), &sizes)
	return &store.Environment{
		ID:                 r.ID,
		WorkspaceID:        r.WorkspaceID,
		Name:               r.Name,
		Kind:               store.EnvironmentKind(r.Kind),
		Description:        r.Description,
		EnvVars:            envVars,
		ConnectionBindings: conns,
		Policies:           pols,
		AllowedEngineSizes: sizes,
		DefaultEngineSize:  r.DefaultEngineSize,
		CreatedAt:          r.CreatedAt,
		UpdatedAt:          r.UpdatedAt,
	}
}

func (d *sqlDB) CreateEnvironment(ctx context.Context, env *store.Environment) error {
	row := toEnvironmentRow(env)
	if err := d.g.WithContext(ctx).Create(&row).Error; err != nil {
		if isConflict(err) {
			return store.ErrConflict
		}
		return err
	}
	return nil
}

func (d *sqlDB) GetEnvironment(ctx context.Context, id string) (*store.Environment, error) {
	var row environmentRow
	if err := d.g.WithContext(ctx).First(&row, "id = ?", id).Error; err != nil {
		if errors.Is(err, gorm.ErrRecordNotFound) {
			return nil, store.ErrNotFound
		}
		return nil, err
	}
	return row.toStore(), nil
}

func (d *sqlDB) GetEnvironmentByName(ctx context.Context, workspaceID, name string) (*store.Environment, error) {
	var row environmentRow
	if err := d.g.WithContext(ctx).First(&row, "workspace_id = ? AND name = ?", workspaceID, name).Error; err != nil {
		if errors.Is(err, gorm.ErrRecordNotFound) {
			return nil, store.ErrNotFound
		}
		return nil, err
	}
	return row.toStore(), nil
}

func (d *sqlDB) ListEnvironments(ctx context.Context, workspaceID string) ([]*store.Environment, error) {
	var rows []environmentRow
	if err := d.g.WithContext(ctx).
		Where("workspace_id = ?", workspaceID).
		Order("created_at ASC, name ASC").
		Find(&rows).Error; err != nil {
		return nil, err
	}
	out := make([]*store.Environment, len(rows))
	for i := range rows {
		out[i] = rows[i].toStore()
	}
	return out, nil
}

func (d *sqlDB) UpdateEnvironment(ctx context.Context, env *store.Environment) error {
	row := toEnvironmentRow(env)
	res := d.g.WithContext(ctx).Model(&environmentRow{}).
		Where("id = ?", env.ID).
		Updates(map[string]any{
			"name":                 row.Name,
			"kind":                 row.Kind,
			"description":          row.Description,
			"env_vars":             row.EnvVars,
			"connection_bindings":  row.ConnectionBindings,
			"policies":             row.Policies,
			"allowed_engine_sizes": row.AllowedEngineSizes,
			"default_engine_size":  row.DefaultEngineSize,
			"updated_at":           row.UpdatedAt,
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
}

func (d *sqlDB) DeleteEnvironment(ctx context.Context, id string) error {
	res := d.g.WithContext(ctx).Delete(&environmentRow{}, "id = ?", id)
	if res.Error != nil {
		return res.Error
	}
	if res.RowsAffected == 0 {
		return store.ErrNotFound
	}
	return nil
}

type workspaceQuotaRow struct {
	WorkspaceID    string    `gorm:"primaryKey;column:workspace_id"`
	MaxEngineUnits int       `gorm:"column:max_engine_units"`
	MaxDeployments int       `gorm:"column:max_deployments"`
	MaxInstances   int       `gorm:"column:max_instances"`
	UpdatedAt      time.Time `gorm:"column:updated_at"`
}

func (workspaceQuotaRow) TableName() string { return "workspace_quotas" }

func (d *sqlDB) GetWorkspaceQuota(ctx context.Context, workspaceID string) (*store.WorkspaceQuota, error) {
	var row workspaceQuotaRow
	if err := d.g.WithContext(ctx).First(&row, "workspace_id = ?", workspaceID).Error; err != nil {
		if errors.Is(err, gorm.ErrRecordNotFound) {
			return nil, store.ErrNotFound
		}
		return nil, err
	}
	return &store.WorkspaceQuota{
		WorkspaceID:    row.WorkspaceID,
		MaxEngineUnits: row.MaxEngineUnits,
		MaxDeployments: row.MaxDeployments,
		MaxInstances:   row.MaxInstances,
		UpdatedAt:      row.UpdatedAt,
	}, nil
}

func (d *sqlDB) UpsertWorkspaceQuota(ctx context.Context, q *store.WorkspaceQuota) error {
	row := workspaceQuotaRow{
		WorkspaceID:    q.WorkspaceID,
		MaxEngineUnits: q.MaxEngineUnits,
		MaxDeployments: q.MaxDeployments,
		MaxInstances:   q.MaxInstances,
		UpdatedAt:      q.UpdatedAt,
	}
	return d.g.WithContext(ctx).Clauses(clause.OnConflict{
		Columns:   []clause.Column{{Name: "workspace_id"}},
		DoUpdates: clause.AssignmentColumns([]string{"max_engine_units", "max_deployments", "max_instances", "updated_at"}),
	}).Create(&row).Error
}

type applicationDeploymentRow struct {
	ID            string    `gorm:"primaryKey"`
	WorkspaceID   string    `gorm:"column:workspace_id"`
	ApplicationID string    `gorm:"column:application_id"`
	EnvironmentID string    `gorm:"column:environment_id"`
	ReleaseID     string    `gorm:"column:release_id"`
	EngineSize    string    `gorm:"column:engine_size"`
	EngineUnits   int       `gorm:"column:engine_units"`
	Status        string    `gorm:"column:status"`
	DeployedBy    string    `gorm:"column:deployed_by"`
	CreatedAt     time.Time `gorm:"column:created_at"`
	UpdatedAt     time.Time `gorm:"column:updated_at"`
}

func (applicationDeploymentRow) TableName() string { return "application_deployments" }

func (r applicationDeploymentRow) toStore() *store.ApplicationDeployment {
	return &store.ApplicationDeployment{
		ID:            r.ID,
		WorkspaceID:   r.WorkspaceID,
		ApplicationID: r.ApplicationID,
		EnvironmentID: r.EnvironmentID,
		ReleaseID:     r.ReleaseID,
		EngineSize:    r.EngineSize,
		EngineUnits:   r.EngineUnits,
		Status:        r.Status,
		DeployedBy:    r.DeployedBy,
		CreatedAt:     r.CreatedAt,
		UpdatedAt:     r.UpdatedAt,
	}
}

func (d *sqlDB) UpsertApplicationDeployment(ctx context.Context, dep *store.ApplicationDeployment) error {
	row := applicationDeploymentRow{
		ID:            dep.ID,
		WorkspaceID:   dep.WorkspaceID,
		ApplicationID: dep.ApplicationID,
		EnvironmentID: dep.EnvironmentID,
		ReleaseID:     dep.ReleaseID,
		EngineSize:    dep.EngineSize,
		EngineUnits:   dep.EngineUnits,
		Status:        dep.Status,
		DeployedBy:    dep.DeployedBy,
		CreatedAt:     dep.CreatedAt,
		UpdatedAt:     dep.UpdatedAt,
	}
	return d.g.WithContext(ctx).Clauses(clause.OnConflict{
		Columns:   []clause.Column{{Name: "application_id"}, {Name: "environment_id"}},
		DoUpdates: clause.AssignmentColumns([]string{"release_id", "engine_size", "engine_units", "status", "deployed_by", "updated_at"}),
	}).Create(&row).Error
}

func (d *sqlDB) GetApplicationDeployment(ctx context.Context, id string) (*store.ApplicationDeployment, error) {
	var row applicationDeploymentRow
	if err := d.g.WithContext(ctx).First(&row, "id = ?", id).Error; err != nil {
		if errors.Is(err, gorm.ErrRecordNotFound) {
			return nil, store.ErrNotFound
		}
		return nil, err
	}
	return row.toStore(), nil
}

func (d *sqlDB) GetApplicationDeploymentByAppEnv(ctx context.Context, applicationID, environmentID string) (*store.ApplicationDeployment, error) {
	var row applicationDeploymentRow
	if err := d.g.WithContext(ctx).First(&row, "application_id = ? AND environment_id = ?", applicationID, environmentID).Error; err != nil {
		if errors.Is(err, gorm.ErrRecordNotFound) {
			return nil, store.ErrNotFound
		}
		return nil, err
	}
	return row.toStore(), nil
}

func (d *sqlDB) ListApplicationDeployments(ctx context.Context, applicationID string) ([]*store.ApplicationDeployment, error) {
	var rows []applicationDeploymentRow
	if err := d.g.WithContext(ctx).
		Where("application_id = ?", applicationID).
		Order("created_at ASC").
		Find(&rows).Error; err != nil {
		return nil, err
	}
	out := make([]*store.ApplicationDeployment, len(rows))
	for i := range rows {
		out[i] = rows[i].toStore()
	}
	return out, nil
}

func (d *sqlDB) ListWorkspaceDeployments(ctx context.Context, workspaceID string) ([]*store.ApplicationDeployment, error) {
	var rows []applicationDeploymentRow
	if err := d.g.WithContext(ctx).
		Where("workspace_id = ?", workspaceID).
		Order("updated_at DESC").
		Find(&rows).Error; err != nil {
		return nil, err
	}
	out := make([]*store.ApplicationDeployment, len(rows))
	for i := range rows {
		out[i] = rows[i].toStore()
	}
	return out, nil
}

func (d *sqlDB) DeleteApplicationDeployment(ctx context.Context, id string) error {
	res := d.g.WithContext(ctx).Delete(&applicationDeploymentRow{}, "id = ?", id)
	if res.Error != nil {
		return res.Error
	}
	if res.RowsAffected == 0 {
		return store.ErrNotFound
	}
	return nil
}
