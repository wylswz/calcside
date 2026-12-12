package store

import (
	"context"
	"time"

	"calcside/internal/types"
)

const (
	InvitationKindWorkspace = "workspace"
	InvitationKindShare     = "share"

	InvitationPending  = "pending"
	InvitationAccepted = "accepted"
	InvitationDeclined = "declined"
	InvitationRevoked  = "revoked"

	DefaultMaxWorkspacesPerUser        = 20
	DefaultMaxApplicationsPerUser      = 50
	DefaultMaxKeysPerWorkspace         = 100
	DefaultMaxSecretsPerWorkspace      = 100
	DefaultMaxPoliciesPerWorkspace     = 100
	DefaultMaxModulesPerWorkspace      = 100
	DefaultMaxLLMProvidersPerWorkspace = 50
	DefaultMaxReleasesPerApplication   = 200
)

// WorkspaceInvitation represents a non-enumerating invitation for a user to
// join a workspace or accept a shared instance.
type WorkspaceInvitation struct {
	ID          string     `json:"id"`
	WorkspaceID string     `json:"workspace_id"`
	Kind        string     `json:"kind"`
	InstanceID  string     `json:"instance_id,omitempty"`
	Email       string     `json:"email"`
	Role        types.Role `json:"role"`
	InvitedBy   string     `json:"invited_by"`
	Status      string     `json:"status"`
	CreatedAt   time.Time  `json:"created_at"`
	ExpiresAt   time.Time  `json:"expires_at"`
	RespondedAt *time.Time `json:"responded_at,omitempty"`
}

// GuardrailsStore defines suspension, atomic global quota admission,
// workspace entity counting, and blind invitation persistence operations.
type GuardrailsStore interface {
	SetUserSuspended(ctx context.Context, userID string, suspendedAt *time.Time, reason string) error
	SetWorkspaceSuspended(ctx context.Context, workspaceID string, suspendedAt *time.Time, reason string) error
	DisableWorkspacePersistentInstances(ctx context.Context, workspaceID string, now time.Time) (int, error)
	DeleteUserSessions(ctx context.Context, userID string) (int, error)
	RevokeAllUserKeys(ctx context.Context, userID string) (int, error)
	ListUserInstances(ctx context.Context, userID string, status types.InstanceStatus) ([]*Instance, error)

	CountUserLiveInstances(ctx context.Context, userID string) (int, error)
	CountKeyLiveInstances(ctx context.Context, keyID string) (int, error)
	CountUserApplications(ctx context.Context, userID string) (int, error)
	CountUserWorkspaces(ctx context.Context, userID string) (int, error)
	CountWorkspaceKeys(ctx context.Context, workspaceID string) (int, error)
	CountWorkspaceSecrets(ctx context.Context, workspaceID string) (int, error)
	CountWorkspacePolicies(ctx context.Context, workspaceID string) (int, error)
	CountWorkspaceModules(ctx context.Context, workspaceID string) (int, error)
	CountWorkspaceLLMProviders(ctx context.Context, workspaceID string) (int, error)
	CountApplicationReleases(ctx context.Context, workspaceID, applicationID string) (int, error)

	// CreateInstanceWithQuota atomically locks the owning user, checks global
	// live-instance quota across all workspaces (and optional restricted key
	// quota), and inserts the instance row in the same transaction.
	CreateInstanceWithQuota(ctx context.Context, in *Instance, maxPerUser, maxPerKey int) error
	// CreateApplicationWithQuota atomically locks the owning user, checks
	// global application quota across all workspaces, and inserts the
	// application row in the same transaction.
	CreateApplicationWithQuota(ctx context.Context, a *Application, maxPerUser int) error

	CreateInvitation(ctx context.Context, inv *WorkspaceInvitation) error
	GetInvitation(ctx context.Context, id string) (*WorkspaceInvitation, error)
	ListWorkspaceInvitations(ctx context.Context, workspaceID string) ([]*WorkspaceInvitation, error)
	ListInvitationsForEmail(ctx context.Context, email string) ([]*WorkspaceInvitation, error)
	RespondInvitation(ctx context.Context, id, userID, email string, accept bool, now time.Time) (*WorkspaceInvitation, error)
	RevokeInvitation(ctx context.Context, workspaceID, id string, now time.Time) error
}
