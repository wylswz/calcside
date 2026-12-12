// Package admin implements the operator control plane for tenant inspection,
// user/workspace suspension and restoration, credential revocation, and
// emergency instance/execution termination. Every endpoint is gated to
// authenticated operator administrators (is_admin=true, session auth only).
package admin

import (
	"context"
	"errors"
	"strings"
	"time"

	"calcside/cmd/calcside/internal/service"
	"calcside/internal/runtime"
	"calcside/internal/store"
	"calcside/internal/types"
)

// Service executes operator control-plane actions.
type Service struct {
	st  store.Store
	rt  runtime.Runtime
	now func() time.Time
}

// New constructs the operator admin service.
func New(st store.Store, rt runtime.Runtime) *Service {
	return &Service{
		st:  st,
		rt:  rt,
		now: func() time.Time { return time.Now().UTC() },
	}
}

// UserInspection is a redacted operator view of a user account. It never
// contains password hashes, API key secrets, or tenant payloads.
type UserInspection struct {
	ID              string             `json:"id"`
	Email           string             `json:"email"`
	Name            string             `json:"name"`
	Username        string             `json:"username,omitempty"`
	IsAdmin         bool               `json:"is_admin"`
	SuspendedAt     *time.Time         `json:"suspended_at,omitempty"`
	SuspendedReason string             `json:"suspended_reason,omitempty"`
	CreatedAt       time.Time          `json:"created_at"`
	LastLoginAt     time.Time          `json:"last_login_at"`
	LiveInstances   int                `json:"live_instances"`
	Applications    int                `json:"applications"`
	Workspaces      int                `json:"workspaces"`
	Memberships     []MembershipRecord `json:"memberships"`
}

// MembershipRecord summarizes one workspace membership without tenant data.
type MembershipRecord struct {
	WorkspaceID string     `json:"workspace_id"`
	Name        string     `json:"name"`
	Personal    bool       `json:"personal"`
	Role        types.Role `json:"role"`
	Suspended   bool       `json:"suspended"`
}

// WorkspaceInspection is a redacted operator view of a workspace.
type WorkspaceInspection struct {
	ID              string     `json:"id"`
	Name            string     `json:"name"`
	Personal        bool       `json:"personal"`
	SuspendedAt     *time.Time `json:"suspended_at,omitempty"`
	SuspendedReason string     `json:"suspended_reason,omitempty"`
	CreatedAt       time.Time  `json:"created_at"`
	MemberCount     int        `json:"member_count"`
	LiveInstances   int        `json:"live_instances"`
	APIKeys         int        `json:"api_keys"`
	Secrets         int        `json:"secrets"`
	Policies        int        `json:"policies"`
	Modules         int        `json:"modules"`
	LLMProviders    int        `json:"llm_providers"`
}

// SuspendResult summarizes enforcement side effects of a suspension action.
type SuspendResult struct {
	TargetID            string    `json:"target_id"`
	SuspendedAt         time.Time `json:"suspended_at"`
	Reason              string    `json:"reason,omitempty"`
	SessionsRevoked     int       `json:"sessions_revoked"`
	KeysRevoked         int       `json:"keys_revoked"`
	InstancesTerminated int       `json:"instances_terminated"`
	PersistentDisabled  int       `json:"persistent_disabled"`
}

// RevokeResult summarizes credential revocation side effects.
type RevokeResult struct {
	UserID          string `json:"user_id"`
	SessionsRevoked int    `json:"sessions_revoked"`
	KeysRevoked     int    `json:"keys_revoked"`
}

// TerminateResult summarizes operator instance termination.
type TerminateResult struct {
	InstanceID  string `json:"instance_id"`
	WorkspaceID string `json:"workspace_id"`
	Terminated  bool   `json:"terminated"`
}

func (s *Service) InspectUser(ctx context.Context, userID string) (*UserInspection, error) {
	u, err := s.st.GetUser(ctx, userID)
	if err != nil {
		if errors.Is(err, store.ErrNotFound) {
			return nil, service.NotFound("user not found")
		}
		return nil, service.Internal(err)
	}
	liveInst, err := s.st.CountUserLiveInstances(ctx, userID)
	if err != nil {
		return nil, service.Internal(err)
	}
	apps, err := s.st.CountUserApplications(ctx, userID)
	if err != nil {
		return nil, service.Internal(err)
	}
	wsCount, err := s.st.CountUserWorkspaces(ctx, userID)
	if err != nil {
		return nil, service.Internal(err)
	}
	ms, err := s.st.ListMemberships(ctx, userID)
	if err != nil {
		return nil, service.Internal(err)
	}
	recs := make([]MembershipRecord, 0, len(ms))
	for _, m := range ms {
		recs = append(recs, MembershipRecord{
			WorkspaceID: m.Workspace.ID,
			Name:        m.Workspace.Name,
			Personal:    m.Workspace.Personal,
			Role:        m.Role,
			Suspended:   m.Workspace.SuspendedAt != nil,
		})
	}
	return &UserInspection{
		ID:              u.ID,
		Email:           u.Email,
		Name:            u.Name,
		Username:        u.Username,
		IsAdmin:         u.IsAdmin,
		SuspendedAt:     u.SuspendedAt,
		SuspendedReason: u.SuspendedReason,
		CreatedAt:       u.CreatedAt,
		LastLoginAt:     u.LastLoginAt,
		LiveInstances:   liveInst,
		Applications:    apps,
		Workspaces:      wsCount,
		Memberships:     recs,
	}, nil
}

func (s *Service) SuspendUser(ctx context.Context, userID, reason string) (*SuspendResult, error) {
	u, err := s.st.GetUser(ctx, userID)
	if err != nil {
		if errors.Is(err, store.ErrNotFound) {
			return nil, service.NotFound("user not found")
		}
		return nil, service.Internal(err)
	}
	now := s.now().UTC()
	reason = strings.TrimSpace(reason)
	if len(reason) > 500 {
		reason = reason[:500]
	}
	if err := s.st.SetUserSuspended(ctx, u.ID, &now, reason); err != nil {
		return nil, service.Internal(err)
	}
	sessN, err := s.st.DeleteUserSessions(ctx, u.ID)
	if err != nil {
		return nil, service.Internal(err)
	}
	keyN, err := s.st.RevokeAllUserKeys(ctx, u.ID)
	if err != nil {
		return nil, service.Internal(err)
	}
	termN, err := s.terminateUserInstances(ctx, u.ID, now)
	if err != nil {
		return nil, service.Internal(err)
	}
	// Fence persistent instances in the user's personal workspace so they stop
	// consuming worker capacity immediately.
	persN, err := s.st.DisableWorkspacePersistentInstances(ctx, store.PersonalWorkspaceID(u.ID), now)
	if err != nil {
		return nil, service.Internal(err)
	}
	return &SuspendResult{
		TargetID:            u.ID,
		SuspendedAt:         now,
		Reason:              reason,
		SessionsRevoked:     sessN,
		KeysRevoked:         keyN,
		InstancesTerminated: termN,
		PersistentDisabled:  persN,
	}, nil
}

func (s *Service) RestoreUser(ctx context.Context, userID string) error {
	if err := s.st.SetUserSuspended(ctx, userID, nil, ""); err != nil {
		if errors.Is(err, store.ErrNotFound) {
			return service.NotFound("user not found")
		}
		return service.Internal(err)
	}
	return nil
}

func (s *Service) RevokeUserCredentials(ctx context.Context, userID string) (*RevokeResult, error) {
	if _, err := s.st.GetUser(ctx, userID); err != nil {
		if errors.Is(err, store.ErrNotFound) {
			return nil, service.NotFound("user not found")
		}
		return nil, service.Internal(err)
	}
	sessN, err := s.st.DeleteUserSessions(ctx, userID)
	if err != nil {
		return nil, service.Internal(err)
	}
	keyN, err := s.st.RevokeAllUserKeys(ctx, userID)
	if err != nil {
		return nil, service.Internal(err)
	}
	return &RevokeResult{
		UserID:          userID,
		SessionsRevoked: sessN,
		KeysRevoked:     keyN,
	}, nil
}

func (s *Service) InspectWorkspace(ctx context.Context, workspaceID string) (*WorkspaceInspection, error) {
	w, err := s.st.GetWorkspace(ctx, workspaceID)
	if err != nil {
		if errors.Is(err, store.ErrNotFound) {
			return nil, service.NotFound("workspace not found")
		}
		return nil, service.Internal(err)
	}
	members, err := s.st.ListMembers(ctx, workspaceID)
	if err != nil {
		return nil, service.Internal(err)
	}
	live, err := s.st.ListInstances(ctx, store.InstanceFilter{WorkspaceID: workspaceID, Status: types.InstanceRunning, Limit: store.MaxInstanceListLimit})
	if err != nil {
		return nil, service.Internal(err)
	}
	keys, err := s.st.CountWorkspaceKeys(ctx, workspaceID)
	if err != nil {
		return nil, service.Internal(err)
	}
	secs, err := s.st.CountWorkspaceSecrets(ctx, workspaceID)
	if err != nil {
		return nil, service.Internal(err)
	}
	pols, err := s.st.CountWorkspacePolicies(ctx, workspaceID)
	if err != nil {
		return nil, service.Internal(err)
	}
	mods, err := s.st.CountWorkspaceModules(ctx, workspaceID)
	if err != nil {
		return nil, service.Internal(err)
	}
	llms, err := s.st.CountWorkspaceLLMProviders(ctx, workspaceID)
	if err != nil {
		return nil, service.Internal(err)
	}
	return &WorkspaceInspection{
		ID:              w.ID,
		Name:            w.Name,
		Personal:        w.Personal,
		SuspendedAt:     w.SuspendedAt,
		SuspendedReason: w.SuspendedReason,
		CreatedAt:       w.CreatedAt,
		MemberCount:     len(members),
		LiveInstances:   len(live),
		APIKeys:         keys,
		Secrets:         secs,
		Policies:        pols,
		Modules:         mods,
		LLMProviders:    llms,
	}, nil
}

func (s *Service) SuspendWorkspace(ctx context.Context, workspaceID, reason string) (*SuspendResult, error) {
	if _, err := s.st.GetWorkspace(ctx, workspaceID); err != nil {
		if errors.Is(err, store.ErrNotFound) {
			return nil, service.NotFound("workspace not found")
		}
		return nil, service.Internal(err)
	}
	now := s.now().UTC()
	reason = strings.TrimSpace(reason)
	if len(reason) > 500 {
		reason = reason[:500]
	}
	if err := s.st.SetWorkspaceSuspended(ctx, workspaceID, &now, reason); err != nil {
		return nil, service.Internal(err)
	}
	termN, err := s.terminateWorkspaceInstances(ctx, workspaceID, now)
	if err != nil {
		return nil, service.Internal(err)
	}
	persN, err := s.st.DisableWorkspacePersistentInstances(ctx, workspaceID, now)
	if err != nil {
		return nil, service.Internal(err)
	}
	return &SuspendResult{
		TargetID:            workspaceID,
		SuspendedAt:         now,
		Reason:              reason,
		InstancesTerminated: termN,
		PersistentDisabled:  persN,
	}, nil
}

func (s *Service) RestoreWorkspace(ctx context.Context, workspaceID string) error {
	if err := s.st.SetWorkspaceSuspended(ctx, workspaceID, nil, ""); err != nil {
		if errors.Is(err, store.ErrNotFound) {
			return service.NotFound("workspace not found")
		}
		return service.Internal(err)
	}
	return nil
}

func (s *Service) TerminateInstance(ctx context.Context, instanceID string) (*TerminateResult, error) {
	loc, err := s.st.LocateTenantResource(ctx, store.ResourceInstance, instanceID)
	if err != nil {
		if errors.Is(err, store.ErrNotFound) {
			return nil, service.NotFound("instance not found")
		}
		return nil, service.Internal(err)
	}
	in, err := s.st.GetInstance(ctx, loc.WorkspaceID, instanceID)
	if err != nil {
		if errors.Is(err, store.ErrNotFound) {
			return nil, service.NotFound("instance not found")
		}
		return nil, service.Internal(err)
	}
	if err := s.terminateOne(ctx, in, s.now().UTC()); err != nil {
		return nil, service.Internal(err)
	}
	return &TerminateResult{
		InstanceID:  in.ID,
		WorkspaceID: in.WorkspaceID,
		Terminated:  true,
	}, nil
}

func (s *Service) terminateUserInstances(ctx context.Context, userID string, now time.Time) (int, error) {
	terminated := 0
	for _, st := range []types.InstanceStatus{types.InstanceRunning, types.InstanceLost} {
		list, err := s.st.ListUserInstances(ctx, userID, st)
		if err != nil {
			return terminated, err
		}
		for _, in := range list {
			if err := s.terminateOne(ctx, in, now); err != nil {
				return terminated, err
			}
			terminated++
		}
	}
	return terminated, nil
}

func (s *Service) terminateWorkspaceInstances(ctx context.Context, workspaceID string, now time.Time) (int, error) {
	terminated := 0
	for _, st := range []types.InstanceStatus{types.InstanceRunning, types.InstanceLost} {
		list, err := s.st.ListInstances(ctx, store.InstanceFilter{
			WorkspaceID: workspaceID,
			Status:      st,
			Limit:       store.MaxInstanceListLimit,
		})
		if err != nil {
			return terminated, err
		}
		for _, in := range list {
			if err := s.terminateOne(ctx, in, now); err != nil {
				return terminated, err
			}
			terminated++
		}
	}
	return terminated, nil
}

func (s *Service) terminateOne(ctx context.Context, in *store.Instance, now time.Time) error {
	if s.rt != nil && in.Status == types.InstanceRunning {
		_, _ = s.rt.Delete(ctx, &runtime.DeleteRequest{
			InstanceID: in.ID,
			Owner:      runtime.Owner{UserID: in.UserID},
			Epoch:      in.LeaseEpoch,
		})
	}
	if err := s.st.SettleInstance(ctx, in.ID, types.InstanceDeleted, now); err != nil {
		return err
	}
	_ = s.st.RevokeBoundKeys(ctx, in.ID)
	return nil
}
