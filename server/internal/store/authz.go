package store

import (
	"context"
	"time"
)

// ResourceGrant records a fine-grained resource-level permission grant
// (ReBAC tuple: resource_type:resource_id#relation@user:subject_id).
type ResourceGrant struct {
	ID           string    `json:"id"`
	WorkspaceID  string    `json:"workspace_id"`
	ResourceType string    `json:"resource_type"`
	ResourceID   string    `json:"resource_id"`
	Relation     string    `json:"relation"`
	SubjectID    string    `json:"subject_id"`
	GrantedBy    string    `json:"granted_by"`
	CreatedAt    time.Time `json:"created_at"`
}

// Visibility levels for resources. Resources default to private
// (visible only to creator + explicitly shared users + workspace owners).
const (
	VisibilityPrivate   = "private"
	VisibilityWorkspace = "workspace"
	VisibilityPublic    = "public"
)

// ResourceVisibility stores ownership and sharing visibility for any
// resource (application, instance, environment, connection, secret, etc.).
type ResourceVisibility struct {
	ResourceType string    `json:"resource_type"`
	ResourceID   string    `json:"resource_id"`
	WorkspaceID  string    `json:"workspace_id"`
	OwnerID      string    `json:"owner_id"`
	Visibility   string    `json:"visibility"`
	UpdatedAt    time.Time `json:"updated_at"`
}

// AuthzStore persists fine-grained resource grants and resource visibility.
type AuthzStore interface {
	CreateResourceGrant(ctx context.Context, g *ResourceGrant) error
	GetResourceGrant(ctx context.Context, id string) (*ResourceGrant, error)
	ListWorkspaceResourceGrants(ctx context.Context, workspaceID string) ([]*ResourceGrant, error)
	ListResourceGrantsByResource(ctx context.Context, resourceType, resourceID string) ([]*ResourceGrant, error)
	ListSubjectResourceGrants(ctx context.Context, subjectID, resourceType string) ([]*ResourceGrant, error)
	DeleteResourceGrant(ctx context.Context, id string) error

	GetResourceVisibility(ctx context.Context, resourceType, resourceID string) (*ResourceVisibility, error)
	UpsertResourceVisibility(ctx context.Context, v *ResourceVisibility) error
}
