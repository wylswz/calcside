package store

import (
	"context"
	"time"
)

// EnvironmentKind classifies how an environment is used.
type EnvironmentKind string

const (
	EnvironmentKindDev    EnvironmentKind = "dev"
	EnvironmentKindDebug  EnvironmentKind = "debug"
	EnvironmentKindDeploy EnvironmentKind = "deploy"
)

// Environment holds workspace-scoped runtime configuration (env vars,
// connection bindings, policies, and allowed compute engine sizes) independent
// of application code.
type Environment struct {
	ID                 string            `json:"id"`
	WorkspaceID        string            `json:"workspace_id"`
	Name               string            `json:"name"`
	Kind               EnvironmentKind   `json:"kind"`
	Description        string            `json:"description"`
	EnvVars            map[string]string `json:"env_vars"`
	ConnectionBindings map[string]string `json:"connection_bindings"`
	Policies           []string          `json:"policies"`
	AllowedEngineSizes []string          `json:"allowed_engine_sizes"`
	DefaultEngineSize  string            `json:"default_engine_size"`
	CreatedAt          time.Time         `json:"created_at"`
	UpdatedAt          time.Time         `json:"updated_at"`
}

// WorkspaceQuota defines tenant-level compute ceilings for a workspace.
type WorkspaceQuota struct {
	WorkspaceID    string    `json:"workspace_id"`
	MaxEngineUnits int       `json:"max_engine_units"`
	MaxDeployments int       `json:"max_deployments"`
	MaxInstances   int       `json:"max_instances"`
	UpdatedAt      time.Time `json:"updated_at"`
}

// ApplicationDeployment binds an application release to a specific Environment
// and Engine Size, reserving EngineUnits against the workspace quota.
type ApplicationDeployment struct {
	ID            string    `json:"id"`
	WorkspaceID   string    `json:"workspace_id"`
	ApplicationID string    `json:"application_id"`
	EnvironmentID string    `json:"environment_id"`
	ReleaseID     string    `json:"release_id"`
	EngineSize    string    `json:"engine_size"`
	EngineUnits   int       `json:"engine_units"`
	Status        string    `json:"status"`
	DeployedBy    string    `json:"deployed_by"`
	CreatedAt     time.Time `json:"created_at"`
	UpdatedAt     time.Time `json:"updated_at"`
}

// ComputeStore persists environments, workspace compute quotas, and
// application deployments.
type ComputeStore interface {
	CreateEnvironment(ctx context.Context, env *Environment) error
	GetEnvironment(ctx context.Context, id string) (*Environment, error)
	GetEnvironmentByName(ctx context.Context, workspaceID, name string) (*Environment, error)
	ListEnvironments(ctx context.Context, workspaceID string) ([]*Environment, error)
	UpdateEnvironment(ctx context.Context, env *Environment) error
	DeleteEnvironment(ctx context.Context, id string) error

	GetWorkspaceQuota(ctx context.Context, workspaceID string) (*WorkspaceQuota, error)
	UpsertWorkspaceQuota(ctx context.Context, q *WorkspaceQuota) error

	UpsertApplicationDeployment(ctx context.Context, d *ApplicationDeployment) error
	GetApplicationDeployment(ctx context.Context, id string) (*ApplicationDeployment, error)
	GetApplicationDeploymentByAppEnv(ctx context.Context, applicationID, environmentID string) (*ApplicationDeployment, error)
	ListApplicationDeployments(ctx context.Context, applicationID string) ([]*ApplicationDeployment, error)
	ListWorkspaceDeployments(ctx context.Context, workspaceID string) ([]*ApplicationDeployment, error)
	DeleteApplicationDeployment(ctx context.Context, id string) error
}
