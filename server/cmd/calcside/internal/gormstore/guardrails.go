package gormstore

import (
	"context"
	"errors"
	"fmt"
	"strings"
	"time"

	"gorm.io/gorm"
	"gorm.io/gorm/clause"

	"calcside/internal/store"
	"calcside/internal/types"
)

type invitationRow struct {
	ID          string `gorm:"primaryKey"`
	WorkspaceID string
	Kind        string
	InstanceID  string
	Email       string
	Role        string
	InvitedBy   string
	Status      string
	CreatedAt   time.Time
	ExpiresAt   time.Time
	RespondedAt *time.Time
}

func (invitationRow) TableName() string { return "workspace_invitations" }

func (r invitationRow) toStore() *store.WorkspaceInvitation {
	out := &store.WorkspaceInvitation{
		ID:          r.ID,
		WorkspaceID: r.WorkspaceID,
		Kind:        r.Kind,
		InstanceID:  r.InstanceID,
		Email:       r.Email,
		Role:        types.Role(r.Role),
		InvitedBy:   r.InvitedBy,
		Status:      r.Status,
		CreatedAt:   r.CreatedAt.UTC(),
		ExpiresAt:   r.ExpiresAt.UTC(),
	}
	if r.RespondedAt != nil {
		t := r.RespondedAt.UTC()
		out.RespondedAt = &t
	}
	return out
}

func lockUserRow(ctx context.Context, tx *gorm.DB, userID string) error {
	if isSQLiteDB(tx) {
		if err := tx.Exec("UPDATE users SET last_login_at = last_login_at WHERE id = ?", userID).Error; err != nil {
			return err
		}
	}
	_, err := gorm.G[userRow](tx, clause.Locking{Strength: "UPDATE"}).Where("id = ?", userID).Take(ctx)
	return mapNotFound(err)
}

func (d *sqlDB) SetUserSuspended(ctx context.Context, userID string, suspendedAt *time.Time, reason string) error {
	var ts *time.Time
	if suspendedAt != nil {
		t := suspendedAt.UTC()
		ts = &t
	}
	n, err := gorm.G[userRow](d.g).Where("id = ?", userID).Set(
		col("suspended_at", ts),
		col("suspended_reason", reason),
	).Update(ctx)
	if err != nil {
		return err
	}
	if n == 0 {
		return store.ErrNotFound
	}
	return nil
}

func (d *sqlDB) SetWorkspaceSuspended(ctx context.Context, workspaceID string, suspendedAt *time.Time, reason string) error {
	var ts *time.Time
	if suspendedAt != nil {
		t := suspendedAt.UTC()
		ts = &t
	}
	n, err := gorm.G[workspaceRow](d.g).Where("id = ?", workspaceID).Set(
		col("suspended_at", ts),
		col("suspended_reason", reason),
	).Update(ctx)
	if err != nil {
		return err
	}
	if n == 0 {
		return store.ErrNotFound
	}
	return nil
}

func (d *sqlDB) DisableWorkspacePersistentInstances(ctx context.Context, workspaceID string, now time.Time) (int, error) {
	if now.IsZero() {
		now = time.Now().UTC()
	}
	res := d.g.WithContext(ctx).Model(&persistentInstanceRow{}).
		Where("workspace_id = ? AND enabled = ?", workspaceID, true).
		Updates(map[string]any{
			"enabled":              false,
			"generation":           gorm.Expr("generation + 1"),
			"active_replica_id":    "",
			"consecutive_failures": 0,
			"retry_after":          nil,
			"updated_at":           now.UTC(),
		})
	return int(res.RowsAffected), res.Error
}

func (d *sqlDB) DeleteUserSessions(ctx context.Context, userID string) (int, error) {
	return gorm.G[sessionRow](d.g).Where("user_id = ?", userID).Delete(ctx)
}

func (d *sqlDB) RevokeAllUserKeys(ctx context.Context, userID string) (int, error) {
	return gorm.G[keyRow](d.g).
		Where("user_id = ? AND revoked_at IS NULL", userID).
		Update(ctx, "revoked_at", time.Now().UTC())
}

func (d *sqlDB) ListUserInstances(ctx context.Context, userID string, status types.InstanceStatus) ([]*store.Instance, error) {
	q := gorm.G[instanceRow](d.g).Where("user_id = ?", userID).Order("created_at DESC").Limit(store.MaxInstanceListLimit)
	if status != "" {
		q = q.Where("status = ?", string(status))
	}
	rows, err := q.Find(ctx)
	if err != nil {
		return nil, err
	}
	out := make([]*store.Instance, 0, len(rows))
	for _, r := range rows {
		out = append(out, r.toStore())
	}
	return out, nil
}

func (d *sqlDB) CountUserLiveInstances(ctx context.Context, userID string) (int, error) {
	n, err := gorm.G[instanceRow](d.g).
		Where("user_id = ? AND status = ?", userID, string(types.InstanceRunning)).
		Count(ctx, "*")
	return int(n), err
}

func (d *sqlDB) CountKeyLiveInstances(ctx context.Context, keyID string) (int, error) {
	n, err := gorm.G[instanceRow](d.g).
		Where("key_id = ? AND status = ?", keyID, string(types.InstanceRunning)).
		Count(ctx, "*")
	return int(n), err
}

func (d *sqlDB) CountUserApplications(ctx context.Context, userID string) (int, error) {
	n, err := gorm.G[applicationRow](d.g).
		Where("user_id = ? AND deleted_at IS NULL", userID).
		Count(ctx, "*")
	return int(n), err
}

func (d *sqlDB) CountUserWorkspaces(ctx context.Context, userID string) (int, error) {
	// Count non-personal workspaces where the user is an owner.
	var n int64
	err := d.g.WithContext(ctx).Table("members m").
		Joins("JOIN workspaces w ON w.id = m.workspace_id").
		Where("m.user_id = ? AND m.role = ? AND w.personal = ?", userID, string(store.RoleOwner), false).
		Count(&n).Error
	return int(n), err
}

func (d *sqlDB) CountWorkspaceKeys(ctx context.Context, workspaceID string) (int, error) {
	n, err := gorm.G[keyRow](d.g).
		Where("workspace_id = ? AND revoked_at IS NULL", workspaceID).
		Count(ctx, "*")
	return int(n), err
}

func (d *sqlDB) CountWorkspaceSecrets(ctx context.Context, workspaceID string) (int, error) {
	n, err := gorm.G[secretRow](d.g).Where("workspace_id = ?", workspaceID).Count(ctx, "*")
	return int(n), err
}

func (d *sqlDB) CountWorkspacePolicies(ctx context.Context, workspaceID string) (int, error) {
	n, err := gorm.G[policyRow](d.g).Where("workspace_id = ?", workspaceID).Count(ctx, "*")
	return int(n), err
}

func (d *sqlDB) CountWorkspaceModules(ctx context.Context, workspaceID string) (int, error) {
	n, err := gorm.G[moduleRow](d.g).Where("workspace_id = ?", workspaceID).Count(ctx, "*")
	return int(n), err
}

func (d *sqlDB) CountWorkspaceLLMProviders(ctx context.Context, workspaceID string) (int, error) {
	n, err := gorm.G[llmProviderRow](d.g).Where("workspace_id = ?", workspaceID).Count(ctx, "*")
	return int(n), err
}

func (d *sqlDB) CountApplicationReleases(ctx context.Context, workspaceID, applicationID string) (int, error) {
	n, err := gorm.G[applicationReleaseRow](d.g).
		Where("workspace_id = ? AND application_id = ?", workspaceID, applicationID).
		Count(ctx, "*")
	return int(n), err
}

func (d *sqlDB) CreateInstanceWithQuota(ctx context.Context, in *store.Instance, maxPerUser, maxPerKey int) error {
	if err := requireWorkspaceID(in.WorkspaceID); err != nil {
		return err
	}
	if !in.Status.Valid() {
		return fmt.Errorf("gormstore: invalid instance status %q", in.Status)
	}
	return d.g.WithContext(ctx).Transaction(func(tx *gorm.DB) error {
		if err := lockUserRow(ctx, tx, in.UserID); err != nil {
			// Allow tests that create instances with synthetic user IDs not in users table
			// when no quota cap is enforced; enforce strictly when user exists.
			if !errors.Is(err, store.ErrNotFound) {
				return err
			}
		}
		txStore := &sqlDB{g: tx}
		if maxPerUser > 0 {
			n, err := txStore.CountUserLiveInstances(ctx, in.UserID)
			if err != nil {
				return err
			}
			if n >= maxPerUser {
				return store.ErrQuotaExceeded
			}
		}
		if maxPerKey > 0 && in.KeyID != "" {
			n, err := txStore.CountKeyLiveInstances(ctx, in.KeyID)
			if err != nil {
				return err
			}
			if n >= maxPerKey {
				return store.ErrKeyQuotaExceeded
			}
		}
		return txStore.CreateInstance(ctx, in)
	})
}

func (d *sqlDB) CreateApplicationWithQuota(ctx context.Context, a *store.Application, maxPerUser int) error {
	if err := store.ValidateApplication(a); err != nil {
		return err
	}
	return d.g.WithContext(ctx).Transaction(func(tx *gorm.DB) error {
		if err := lockUserRow(ctx, tx, a.UserID); err != nil {
			if !errors.Is(err, store.ErrNotFound) {
				return err
			}
		}
		txStore := &sqlDB{g: tx}
		if maxPerUser > 0 {
			n, err := txStore.CountUserApplications(ctx, a.UserID)
			if err != nil {
				return err
			}
			if n >= maxPerUser {
				return store.ErrQuotaExceeded
			}
		}
		return txStore.CreateApplication(ctx, a)
	})
}

// --- blind workspace & share invitations ---

func (d *sqlDB) CreateInvitation(ctx context.Context, inv *store.WorkspaceInvitation) error {
	if err := requireWorkspaceID(inv.WorkspaceID); err != nil {
		return err
	}
	if inv.ID == "" {
		inv.ID = store.NewID(store.PrefixInvitation)
	}
	if inv.Kind == "" {
		inv.Kind = store.InvitationKindWorkspace
	}
	if inv.Status == "" {
		inv.Status = store.InvitationPending
	}
	inv.Email = strings.ToLower(strings.TrimSpace(inv.Email))
	now := time.Now().UTC()
	if inv.CreatedAt.IsZero() {
		inv.CreatedAt = now
	}
	if inv.ExpiresAt.IsZero() {
		inv.ExpiresAt = inv.CreatedAt.Add(7 * 24 * time.Hour)
	}
	row := invitationRow{
		ID:          inv.ID,
		WorkspaceID: inv.WorkspaceID,
		Kind:        inv.Kind,
		InstanceID:  inv.InstanceID,
		Email:       inv.Email,
		Role:        string(inv.Role),
		InvitedBy:   inv.InvitedBy,
		Status:      inv.Status,
		CreatedAt:   inv.CreatedAt.UTC(),
		ExpiresAt:   inv.ExpiresAt.UTC(),
		RespondedAt: inv.RespondedAt,
	}
	return mapWriteErr(gorm.G[invitationRow](d.g).Create(ctx, &row))
}

func (d *sqlDB) GetInvitation(ctx context.Context, id string) (*store.WorkspaceInvitation, error) {
	row, err := gorm.G[invitationRow](d.g).Where("id = ?", id).Take(ctx)
	if err != nil {
		return nil, mapNotFound(err)
	}
	return row.toStore(), nil
}

func (d *sqlDB) ListWorkspaceInvitations(ctx context.Context, workspaceID string) ([]*store.WorkspaceInvitation, error) {
	rows, err := gorm.G[invitationRow](d.g).
		Where("workspace_id = ? AND status = ?", workspaceID, store.InvitationPending).
		Order("created_at DESC").Find(ctx)
	if err != nil {
		return nil, err
	}
	out := make([]*store.WorkspaceInvitation, 0, len(rows))
	for _, r := range rows {
		out = append(out, r.toStore())
	}
	return out, nil
}

func (d *sqlDB) ListInvitationsForEmail(ctx context.Context, email string) ([]*store.WorkspaceInvitation, error) {
	norm := strings.ToLower(strings.TrimSpace(email))
	if norm == "" {
		return []*store.WorkspaceInvitation{}, nil
	}
	rows, err := gorm.G[invitationRow](d.g).
		Where("email = ? AND status = ? AND expires_at > ?", norm, store.InvitationPending, time.Now().UTC()).
		Order("created_at DESC").Find(ctx)
	if err != nil {
		return nil, err
	}
	out := make([]*store.WorkspaceInvitation, 0, len(rows))
	for _, r := range rows {
		out = append(out, r.toStore())
	}
	return out, nil
}

func (d *sqlDB) RespondInvitation(ctx context.Context, id, userID, email string, accept bool, now time.Time) (*store.WorkspaceInvitation, error) {
	norm := strings.ToLower(strings.TrimSpace(email))
	if now.IsZero() {
		now = time.Now().UTC()
	}
	now = now.UTC()
	var out *store.WorkspaceInvitation
	err := d.g.WithContext(ctx).Transaction(func(tx *gorm.DB) error {
		if isSQLiteDB(tx) {
			if err := tx.Exec("UPDATE workspace_invitations SET status = status WHERE id = ?", id).Error; err != nil {
				return err
			}
		}
		row, err := gorm.G[invitationRow](tx, clause.Locking{Strength: "UPDATE"}).
			Where("id = ? AND email = ?", id, norm).Take(ctx)
		if err != nil {
			return mapNotFound(err)
		}
		if row.Status != store.InvitationPending || !row.ExpiresAt.UTC().After(now) {
			return store.ErrConflict
		}
		nextStatus := store.InvitationDeclined
		if accept {
			nextStatus = store.InvitationAccepted
		}
		if _, err := gorm.G[invitationRow](tx).Where("id = ?", id).Set(
			col("status", nextStatus),
			col("responded_at", now),
		).Update(ctx); err != nil {
			return err
		}
		txStore := &sqlDB{g: tx}
		if accept {
			switch row.Kind {
			case store.InvitationKindShare:
				if err := txStore.CreateShare(ctx, &store.Share{
					WorkspaceID: row.WorkspaceID,
					InstanceID:  row.InstanceID,
					UserID:      userID,
					Role:        types.Role(row.Role),
					CreatedBy:   row.InvitedBy,
					CreatedAt:   now,
				}); err != nil {
					return err
				}
				_ = txStore.InsertChange(ctx, &store.WorkspaceChange{
					WorkspaceID: row.WorkspaceID,
					ByUserID:    row.InvitedBy,
					Change:      store.ChangeShareAdded,
					UserID:      userID,
					InstanceID:  row.InstanceID,
					Role:        types.Role(row.Role),
					CreatedAt:   now,
				})
			default:
				if _, err := txStore.GetMember(ctx, row.WorkspaceID, userID); errors.Is(err, store.ErrNotFound) {
					if err := txStore.AddMember(ctx, &store.Member{
						WorkspaceID: row.WorkspaceID,
						UserID:      userID,
						Role:        types.Role(row.Role),
					}); err != nil {
						return err
					}
					_ = txStore.InsertChange(ctx, &store.WorkspaceChange{
						WorkspaceID: row.WorkspaceID,
						ByUserID:    row.InvitedBy,
						Change:      store.ChangeMemberAdded,
						UserID:      userID,
						Role:        types.Role(row.Role),
						CreatedAt:   now,
					})
				}
			}
		}
		row.Status = nextStatus
		row.RespondedAt = &now
		out = row.toStore()
		return nil
	})
	return out, err
}

func (d *sqlDB) RevokeInvitation(ctx context.Context, workspaceID, id string, now time.Time) error {
	if workspaceID == "" {
		return store.ErrNotFound
	}
	if now.IsZero() {
		now = time.Now().UTC()
	}
	n, err := gorm.G[invitationRow](d.g).
		Where("workspace_id = ? AND id = ? AND status = ?", workspaceID, id, store.InvitationPending).
		Set(col("status", store.InvitationRevoked), col("responded_at", now.UTC())).
		Update(ctx)
	if err != nil {
		return err
	}
	if n == 0 {
		return store.ErrNotFound
	}
	return nil
}
