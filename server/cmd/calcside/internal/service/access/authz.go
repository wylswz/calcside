package access

import (
	"context"
	"crypto/rand"
	"encoding/hex"
	"errors"
	"strings"
	"time"

	"calcside/cmd/calcside/internal/service"
	"calcside/internal/authz"
	"calcside/internal/store"
)

// CapabilityCheckItem is one subject-resource-permission check requested
// by a caller or the Console UI (POST /api/v1/authz/check).
type CapabilityCheckItem struct {
	ResourceType string           `json:"resource_type"`
	ResourceID   string           `json:"resource_id"`
	Permission   authz.Permission `json:"permission"`
}

// CapabilityCheckResult is the boolean outcome of a CapabilityCheckItem.
type CapabilityCheckResult struct {
	ResourceType string           `json:"resource_type"`
	ResourceID   string           `json:"resource_id"`
	Permission   authz.Permission `json:"permission"`
	Allowed      bool             `json:"allowed"`
}

// GrantView enriches a ResourceGrant with subject display info.
type GrantView struct {
	*store.ResourceGrant
	SubjectEmail string `json:"subject_email,omitempty"`
	SubjectName  string `json:"subject_name,omitempty"`
}

// CreateGrantInput requests a fine-grained resource-level or workspace-level grant.
type CreateGrantInput struct {
	WorkspaceID  string
	ResourceType string
	ResourceID   string
	Relation     string
	SubjectID    string
	SubjectEmail string
}

// EffectivePermission is one evaluated permission point in a user's
// workspace permission matrix.
type EffectivePermission struct {
	Permission    authz.Permission `json:"permission"`
	Domain        string           `json:"domain"`
	Label         string           `json:"label"`
	Description   string           `json:"description"`
	GrantRelation string           `json:"grant_relation,omitempty"`
	Allowed       bool             `json:"allowed"`
}

// UserPermissionsView summarizes a user's workspace role, all evaluated
// workspace-level permission points across the 11 domains, and their
// explicit fine-grained grants.
type UserPermissionsView struct {
	WorkspaceID string                `json:"workspace_id"`
	UserID      string                `json:"user_id"`
	Email       string                `json:"email,omitempty"`
	Name        string                `json:"name,omitempty"`
	Role        string                `json:"role"`
	Engine      string                `json:"engine"`
	Permissions []EffectivePermission `json:"permissions"`
	Grants      []GrantView           `json:"grants"`
}

// actionToPerm maps an Action level to its canonical authz.Permission.
func actionToPerm(act Action) authz.Permission {
	switch act {
	case View:
		return authz.PermView
	case Run:
		return authz.PermInvoke
	case Configure:
		return authz.PermConfigure
	case Manage:
		return authz.PermManage
	default:
		return authz.PermManage
	}
}

// permissionAction maps a fine-grained Permission to its Action ceiling
// for API key enforcement (keys never exceed their ceiling even if the
// underlying user holds a stronger ReBAC relation).
func permissionAction(p authz.Permission) Action {
	switch p {
	case authz.PermView, authz.PermViewCompute, authz.PermViewSecrets,
		authz.PermViewLLMProviders, authz.PermViewPolicies, authz.PermViewModules,
		authz.PermViewAudit:
		return View
	case authz.PermRun, authz.PermInvoke, authz.PermDelete, authz.PermUse,
		authz.PermWriteFiles, authz.PermCreateInstance, authz.PermResolveInterrupt:
		return Run
	case authz.PermConfigure, authz.PermEdit, authz.PermDeploy, authz.PermPublish,
		authz.PermManageTriggers, authz.PermShare, authz.PermCreateApplication,
		authz.PermManageEnvironments, authz.PermManageSecrets, authz.PermManageExtensions,
		authz.PermManageConnections, authz.PermManageLLMProviders, authz.PermManagePolicies,
		authz.PermManageModules:
		return Configure
	case authz.PermManage, authz.PermManageSettings, authz.PermManageMembers,
		authz.PermManageGrants, authz.PermManageComputeQuota, authz.PermManageAPIKeys:
		return Manage
	default:
		return Manage
	}
}

// Can evaluates whether actor holds perm on res by intersecting the
// pluggable authz.Engine (Local ReBAC or SpiceDB) with key ceilings,
// bound-key scoping, and interrupt-token isolation. Always fails closed.
func (c *Checker) Can(ctx context.Context, a service.Actor, res authz.Resource, perm authz.Permission) (bool, error) {
	if interruptBound(a) || a.UserID == "" || res.Type == "" || res.ID == "" || perm == "" {
		return false, nil
	}
	if !authz.ValidResourceType(res.Type) {
		return false, nil
	}
	if a.ViaKey() {
		if permissionAction(perm) > ceiling(a) {
			return false, nil
		}
		if a.KeyBoundID != "" && res.Type != authz.ResourceWorkspace && res.ID != a.KeyBoundID {
			return false, nil
		}
		if res.Type == authz.ResourceWorkspace && a.WorkspaceID != res.ID {
			return false, nil
		}
	}
	ok, err := c.Engine().Check(ctx, authz.CheckRequest{
		Subject:    authz.UserSubject(a.UserID),
		Permission: perm,
		Resource:   res,
	})
	if err != nil {
		// Fail closed on authorization backend error.
		return false, service.Internal(err)
	}
	return ok, nil
}

// BatchCan evaluates multiple capability checks for actor in one call
// (used by the Console UI's useCan / <Can> guards).
func (c *Checker) BatchCan(ctx context.Context, a service.Actor, items []CapabilityCheckItem) ([]CapabilityCheckResult, error) {
	out := make([]CapabilityCheckResult, len(items))
	if len(items) == 0 {
		return out, nil
	}
	pendingIdx := make([]int, 0, len(items))
	pendingReqs := make([]authz.CheckRequest, 0, len(items))
	for i, it := range items {
		out[i] = CapabilityCheckResult{
			ResourceType: it.ResourceType,
			ResourceID:   it.ResourceID,
			Permission:   it.Permission,
			Allowed:      false,
		}
		if interruptBound(a) || a.UserID == "" || !authz.ValidResourceType(it.ResourceType) || it.ResourceID == "" || it.Permission == "" {
			continue
		}
		if a.ViaKey() {
			if permissionAction(it.Permission) > ceiling(a) {
				continue
			}
			if a.KeyBoundID != "" && it.ResourceType != authz.ResourceWorkspace && it.ResourceID != a.KeyBoundID {
				continue
			}
			if it.ResourceType == authz.ResourceWorkspace && a.WorkspaceID != it.ResourceID {
				continue
			}
		}
		pendingIdx = append(pendingIdx, i)
		pendingReqs = append(pendingReqs, authz.CheckRequest{
			Subject:    authz.UserSubject(a.UserID),
			Permission: it.Permission,
			Resource:   authz.Resource{Type: it.ResourceType, ID: it.ResourceID},
		})
	}
	if len(pendingReqs) == 0 {
		return out, nil
	}
	allowed, err := c.Engine().BatchCheck(ctx, pendingReqs)
	if err != nil {
		return nil, service.Internal(err)
	}
	for j, idx := range pendingIdx {
		out[idx].Allowed = allowed[j]
	}
	return out, nil
}

// Authorize is a uniform Policy Enforcement Point (PEP) for any
// fine-grained resource: returns nil if allowed, 403 Forbidden if
// visible (has PermView) but unauthorized for perm, or hiddenErr (404)
// if invisible.
func (c *Checker) Authorize(ctx context.Context, a service.Actor, res authz.Resource, perm authz.Permission, hiddenErr error) error {
	ok, err := c.Can(ctx, a, res, perm)
	if err != nil {
		return err
	}
	if ok {
		return nil
	}
	if perm != authz.PermView {
		canView, verr := c.Can(ctx, a, res, authz.PermView)
		if verr != nil {
			return verr
		}
		if canView {
			return service.Forbidden("forbidden")
		}
	}
	return hiddenErr
}

// MyPermissions returns the calling user's own effective permissions
// matrix in wsID. Every workspace member can inspect their own permissions.
func (c *Checker) MyPermissions(ctx context.Context, a service.Actor, wsID string) (*UserPermissionsView, error) {
	if err := c.Authorize(ctx, a, authz.Resource{Type: authz.ResourceWorkspace, ID: wsID}, authz.PermView, service.NotFound("workspace not found")); err != nil {
		return nil, err
	}
	return c.buildUserPermissions(ctx, wsID, a.UserID)
}

// UserPermissions returns a target user's effective permissions matrix
// in wsID. Callers may inspect themselves, or any user if they hold
// workspace:manage_grants.
func (c *Checker) UserPermissions(ctx context.Context, a service.Actor, wsID, targetUserID string) (*UserPermissionsView, error) {
	if targetUserID == a.UserID {
		return c.MyPermissions(ctx, a, wsID)
	}
	if err := c.Authorize(ctx, a, authz.Resource{Type: authz.ResourceWorkspace, ID: wsID}, authz.PermManageGrants, service.NotFound("workspace not found")); err != nil {
		return nil, err
	}
	return c.buildUserPermissions(ctx, wsID, targetUserID)
}

func (c *Checker) buildUserPermissions(ctx context.Context, wsID, userID string) (*UserPermissionsView, error) {
	wsRes := authz.Resource{Type: authz.ResourceWorkspace, ID: wsID}
	reqs := make([]authz.CheckRequest, len(authz.WorkspacePermissionCatalog))
	for i, desc := range authz.WorkspacePermissionCatalog {
		reqs[i] = authz.CheckRequest{
			Subject:    authz.UserSubject(userID),
			Permission: desc.Permission,
			Resource:   wsRes,
		}
	}
	allowed, err := c.Engine().BatchCheck(ctx, reqs)
	if err != nil {
		return nil, service.Internal(err)
	}
	perms := make([]EffectivePermission, len(authz.WorkspacePermissionCatalog))
	for i, desc := range authz.WorkspacePermissionCatalog {
		perms[i] = EffectivePermission{
			Permission:    desc.Permission,
			Domain:        desc.Domain,
			Label:         desc.Label,
			Description:   desc.Description,
			GrantRelation: desc.GrantRel,
			Allowed:       allowed[i],
		}
	}

	var roleStr string
	if m, merr := c.st.GetMember(ctx, wsID, userID); merr == nil && m != nil {
		roleStr = string(m.Role)
	}
	var email, name string
	if u, uerr := c.st.GetUser(ctx, userID); uerr == nil && u != nil {
		email = u.Email
		name = u.Name
	}

	allGrants, err := c.st.ListWorkspaceResourceGrants(ctx, wsID)
	if err != nil {
		return nil, service.Internal(err)
	}
	userGrants := make([]GrantView, 0)
	for _, g := range allGrants {
		if g.SubjectID == userID {
			userGrants = append(userGrants, GrantView{
				ResourceGrant: g,
				SubjectEmail:  email,
				SubjectName:   name,
			})
		}
	}
	return &UserPermissionsView{
		WorkspaceID: wsID,
		UserID:      userID,
		Email:       email,
		Name:        name,
		Role:        roleStr,
		Engine:      c.Engine().Name(),
		Permissions: perms,
		Grants:      userGrants,
	}, nil
}

// CheckSubject allows anyone with workspace:manage_grants to simulate
// whether any subject holds a permission on a resource.
func (c *Checker) CheckSubject(ctx context.Context, a service.Actor, wsID, subjectID string, res authz.Resource, perm authz.Permission) (bool, error) {
	if err := c.Authorize(ctx, a, authz.Resource{Type: authz.ResourceWorkspace, ID: wsID}, authz.PermManageGrants, service.NotFound("workspace not found")); err != nil {
		return false, err
	}
	if !authz.ValidResourceType(res.Type) || strings.TrimSpace(res.ID) == "" || strings.TrimSpace(subjectID) == "" {
		return false, service.BadRequest("subject_id, resource_type, and resource_id are required")
	}
	ok, err := c.Engine().Check(ctx, authz.CheckRequest{
		Subject:    authz.UserSubject(strings.TrimSpace(subjectID)),
		Permission: perm,
		Resource:   res,
	})
	if err != nil {
		return false, service.Internal(err)
	}
	return ok, nil
}

// ListGrants lists all fine-grained resource grants in a workspace.
func (c *Checker) ListGrants(ctx context.Context, a service.Actor, wsID string) ([]GrantView, error) {
	if err := c.Authorize(ctx, a, authz.Resource{Type: authz.ResourceWorkspace, ID: wsID}, authz.PermView, service.NotFound("workspace not found")); err != nil {
		return nil, err
	}
	rows, err := c.st.ListWorkspaceResourceGrants(ctx, wsID)
	if err != nil {
		return nil, service.Internal(err)
	}
	out := make([]GrantView, 0, len(rows))
	for _, r := range rows {
		v := GrantView{ResourceGrant: r}
		if u, uerr := c.st.GetUser(ctx, r.SubjectID); uerr == nil && u != nil {
			v.SubjectEmail = u.Email
			v.SubjectName = u.Name
		}
		out = append(out, v)
	}
	return out, nil
}

// Grant creates a fine-grained resource-level or workspace-level grant.
// Requires workspace:manage_grants (held by workspace owners AND
// delegated iam_admin users — managing user permissions is itself a
// permission). Mirrors the Zanzibar tuple to authz.Engine atomically.
func (c *Checker) Grant(ctx context.Context, a service.Actor, in CreateGrantInput) (*GrantView, error) {
	if err := c.Authorize(ctx, a, authz.Resource{Type: authz.ResourceWorkspace, ID: in.WorkspaceID}, authz.PermManageGrants, service.NotFound("workspace not found")); err != nil {
		return nil, err
	}
	resType := strings.ToLower(strings.TrimSpace(in.ResourceType))
	resID := strings.TrimSpace(in.ResourceID)
	rel := strings.ToLower(strings.TrimSpace(in.Relation))
	if resType == authz.ResourceWorkspace && resID == "" {
		resID = in.WorkspaceID
	}
	if resType == authz.ResourceWorkspace && resID != in.WorkspaceID {
		return nil, service.BadRequest("workspace grant must target the current workspace")
	}
	if !authz.ValidRelationForResource(resType, rel) {
		return nil, service.BadRequest("invalid relation %q for resource type %q", rel, resType)
	}
	if resID == "" {
		return nil, service.BadRequest("resource_id is required")
	}

	subjectID := strings.TrimSpace(in.SubjectID)
	var subjectUser *store.User
	if subjectID == "" && strings.TrimSpace(in.SubjectEmail) != "" {
		u, err := c.st.GetUserByEmail(ctx, strings.TrimSpace(in.SubjectEmail))
		if err != nil {
			if errors.Is(err, store.ErrNotFound) {
				return nil, service.BadRequest("user not found for email %q", in.SubjectEmail)
			}
			return nil, service.Internal(err)
		}
		subjectUser = u
		subjectID = u.ID
	} else if subjectID != "" {
		u, err := c.st.GetUser(ctx, subjectID)
		if err != nil {
			if errors.Is(err, store.ErrNotFound) {
				return nil, service.BadRequest("subject user not found")
			}
			return nil, service.Internal(err)
		}
		subjectUser = u
	} else {
		return nil, service.BadRequest("subject_id or subject_email is required")
	}

	g := &store.ResourceGrant{
		ID:           newGrantID(),
		WorkspaceID:  in.WorkspaceID,
		ResourceType: resType,
		ResourceID:   resID,
		Relation:     rel,
		SubjectID:    subjectID,
		GrantedBy:    a.UserID,
		CreatedAt:    time.Now().UTC(),
	}
	if err := c.st.CreateResourceGrant(ctx, g); err != nil {
		if errors.Is(err, store.ErrConflict) {
			return nil, service.Conflict("grant already exists")
		}
		return nil, service.Internal(err)
	}
	if err := c.Engine().WriteRelationships(ctx, []authz.RelationshipUpdate{
		{
			Op: authz.OpTouch,
			Relationship: authz.Relationship{
				Resource: authz.Resource{Type: resType, ID: resID},
				Relation: rel,
				Subject:  authz.UserSubject(subjectID),
			},
		},
	}); err != nil {
		_ = c.st.DeleteResourceGrant(ctx, g.ID)
		return nil, service.Internal(err)
	}

	v := &GrantView{ResourceGrant: g}
	if subjectUser != nil {
		v.SubjectEmail = subjectUser.Email
		v.SubjectName = subjectUser.Name
	}
	return v, nil
}

// RevokeGrant deletes a fine-grained grant (requires workspace:manage_grants)
// and removes the corresponding Zanzibar tuple from authz.Engine.
func (c *Checker) RevokeGrant(ctx context.Context, a service.Actor, wsID, grantID string) error {
	if err := c.Authorize(ctx, a, authz.Resource{Type: authz.ResourceWorkspace, ID: wsID}, authz.PermManageGrants, service.NotFound("workspace not found")); err != nil {
		return err
	}
	g, err := c.st.GetResourceGrant(ctx, grantID)
	if err != nil {
		if errors.Is(err, store.ErrNotFound) {
			return service.NotFound("grant not found")
		}
		return service.Internal(err)
	}
	if g.WorkspaceID != wsID {
		return service.NotFound("grant not found")
	}
	if err := c.Engine().WriteRelationships(ctx, []authz.RelationshipUpdate{
		{
			Op: authz.OpDelete,
			Relationship: authz.Relationship{
				Resource: authz.Resource{Type: g.ResourceType, ID: g.ResourceID},
				Relation: g.Relation,
				Subject:  authz.UserSubject(g.SubjectID),
			},
		},
	}); err != nil {
		return service.Internal(err)
	}
	if err := c.st.DeleteResourceGrant(ctx, g.ID); err != nil {
		if errors.Is(err, store.ErrNotFound) {
			return service.NotFound("grant not found")
		}
		return service.Internal(err)
	}
	return nil
}

func newGrantID() string {
	var b [8]byte
	_, _ = rand.Read(b[:])
	return "grt_" + hex.EncodeToString(b[:])
}

// ResourceSharingView describes who owns a resource, its visibility
// (private by default | workspace | public), and who has explicit grants.
type ResourceSharingView struct {
	ResourceType     string      `json:"resource_type"`
	ResourceID       string      `json:"resource_id"`
	WorkspaceID      string      `json:"workspace_id"`
	OwnerID          string      `json:"owner_id"`
	Visibility       string      `json:"visibility"`
	CanManageSharing bool        `json:"can_manage_sharing"`
	Grants           []GrantView `json:"grants"`
}

func (c *Checker) resolveResourceMeta(ctx context.Context, resType, resID string) (wsID, ownerID string, err error) {
	switch resType {
	case authz.ResourceApplication:
		app, err := c.st.GetApplication(ctx, resID)
		if err != nil {
			if errors.Is(err, store.ErrNotFound) {
				return "", "", service.NotFound("application not found")
			}
			return "", "", service.Internal(err)
		}
		return app.WorkspaceID, app.UserID, nil
	case authz.ResourceInstance:
		in, err := c.st.GetInstance(ctx, resID)
		if err != nil {
			if errors.Is(err, store.ErrNotFound) {
				return "", "", service.NotFound("instance not found")
			}
			return "", "", service.Internal(err)
		}
		return in.WorkspaceID, in.UserID, nil
	case authz.ResourceEnvironment:
		env, err := c.st.GetEnvironment(ctx, resID)
		if err != nil {
			if errors.Is(err, store.ErrNotFound) {
				return "", "", service.NotFound("environment not found")
			}
			return "", "", service.Internal(err)
		}
		return env.WorkspaceID, "", nil
	case authz.ResourceConnection:
		conn, err := c.st.GetExtensionConnection(ctx, resID)
		if err != nil {
			if errors.Is(err, store.ErrNotFound) {
				return "", "", service.NotFound("connection not found")
			}
			return "", "", service.Internal(err)
		}
		return conn.WorkspaceID, conn.UserID, nil
	case authz.ResourceSecret:
		sec, err := c.st.GetSecret(ctx, resID)
		if err != nil {
			if errors.Is(err, store.ErrNotFound) {
				return "", "", service.NotFound("secret not found")
			}
			return "", "", service.Internal(err)
		}
		return sec.WorkspaceID, sec.UserID, nil
	default:
		return "", "", service.BadRequest("unsupported shareable resource type %q", resType)
	}
}

func (c *Checker) canManageResourceSharing(ctx context.Context, a service.Actor, wsID, ownerID string) bool {
	if a.UserID != "" && ownerID != "" && a.UserID == ownerID {
		return true
	}
	ok, _ := c.Can(ctx, a, authz.Resource{Type: authz.ResourceWorkspace, ID: wsID}, authz.PermManageGrants)
	return ok
}

// GetResourceSharing returns visibility (private by default) and explicit
// shares for a resource.
func (c *Checker) GetResourceSharing(ctx context.Context, a service.Actor, resType, resID string) (*ResourceSharingView, error) {
	wsID, ownerID, err := c.resolveResourceMeta(ctx, resType, resID)
	if err != nil {
		return nil, err
	}
	if err := c.Authorize(ctx, a, authz.Resource{Type: resType, ID: resID}, authz.PermView, service.NotFound("resource not found")); err != nil {
		return nil, err
	}
	vis := store.VisibilityPrivate
	if rv, verr := c.st.GetResourceVisibility(ctx, resType, resID); verr == nil && rv != nil && rv.Visibility != "" {
		vis = rv.Visibility
		if rv.OwnerID != "" {
			ownerID = rv.OwnerID
		}
	}
	rows, err := c.st.ListResourceGrantsByResource(ctx, resType, resID)
	if err != nil {
		return nil, service.Internal(err)
	}
	grants := make([]GrantView, 0, len(rows))
	for _, r := range rows {
		gv := GrantView{ResourceGrant: r}
		if u, uerr := c.st.GetUser(ctx, r.SubjectID); uerr == nil && u != nil {
			gv.SubjectEmail = u.Email
			gv.SubjectName = u.Name
		}
		grants = append(grants, gv)
	}
	return &ResourceSharingView{
		ResourceType:     resType,
		ResourceID:       resID,
		WorkspaceID:      wsID,
		OwnerID:          ownerID,
		Visibility:       vis,
		CanManageSharing: c.canManageResourceSharing(ctx, a, wsID, ownerID),
		Grants:           grants,
	}, nil
}

// SetResourceVisibility updates a resource's visibility (private | workspace | public).
// Allowed for the resource's creator or anyone holding workspace:manage_grants.
func (c *Checker) SetResourceVisibility(ctx context.Context, a service.Actor, resType, resID, visibility string) (*ResourceSharingView, error) {
	wsID, ownerID, err := c.resolveResourceMeta(ctx, resType, resID)
	if err != nil {
		return nil, err
	}
	if !c.canManageResourceSharing(ctx, a, wsID, ownerID) {
		return nil, service.Forbidden("only the resource owner or a permissions admin can change visibility")
	}
	vis := strings.ToLower(strings.TrimSpace(visibility))
	if vis != store.VisibilityPrivate && vis != store.VisibilityWorkspace && vis != store.VisibilityPublic {
		return nil, service.BadRequest("visibility must be private, workspace, or public")
	}
	if ownerID == "" {
		ownerID = a.UserID
	}
	if err := c.st.UpsertResourceVisibility(ctx, &store.ResourceVisibility{
		ResourceType: resType,
		ResourceID:   resID,
		WorkspaceID:  wsID,
		OwnerID:      ownerID,
		Visibility:   vis,
		UpdatedAt:    time.Now().UTC(),
	}); err != nil {
		return nil, service.Internal(err)
	}
	// Mirror workspace_open relation to SpiceDB when opening/closing workspace access.
	op := authz.OpDelete
	if vis == store.VisibilityWorkspace || vis == store.VisibilityPublic {
		op = authz.OpTouch
	}
	_ = c.Engine().WriteRelationships(ctx, []authz.RelationshipUpdate{{
		Op: op,
		Relationship: authz.Relationship{
			Resource: authz.Resource{Type: resType, ID: resID},
			Relation: "workspace",
			Subject:  authz.Subject{Type: authz.ResourceWorkspace, ID: wsID},
		},
	}})
	return c.GetResourceSharing(ctx, a, resType, resID)
}

// ShareResource grants a specific user access to a resource. Allowed for
// the resource's creator or anyone holding workspace:manage_grants.
func (c *Checker) ShareResource(ctx context.Context, a service.Actor, resType, resID, relation, subjectID, subjectEmail string) (*GrantView, error) {
	wsID, ownerID, err := c.resolveResourceMeta(ctx, resType, resID)
	if err != nil {
		return nil, err
	}
	if !c.canManageResourceSharing(ctx, a, wsID, ownerID) {
		return nil, service.Forbidden("only the resource owner or a permissions admin can share this resource")
	}
	rel := strings.ToLower(strings.TrimSpace(relation))
	if !authz.ValidRelationForResource(resType, rel) {
		return nil, service.BadRequest("invalid relation %q for resource type %q", rel, resType)
	}
	sid := strings.TrimSpace(subjectID)
	var subjectUser *store.User
	if sid == "" && strings.TrimSpace(subjectEmail) != "" {
		u, err := c.st.GetUserByEmail(ctx, strings.TrimSpace(subjectEmail))
		if err != nil {
			if errors.Is(err, store.ErrNotFound) {
				return nil, service.BadRequest("user not found for email %q", subjectEmail)
			}
			return nil, service.Internal(err)
		}
		subjectUser = u
		sid = u.ID
	} else if sid != "" {
		u, err := c.st.GetUser(ctx, sid)
		if err != nil {
			if errors.Is(err, store.ErrNotFound) {
				return nil, service.BadRequest("subject user not found")
			}
			return nil, service.Internal(err)
		}
		subjectUser = u
	} else {
		return nil, service.BadRequest("subject_id or subject_email is required")
	}

	g := &store.ResourceGrant{
		ID:           newGrantID(),
		WorkspaceID:  wsID,
		ResourceType: resType,
		ResourceID:   resID,
		Relation:     rel,
		SubjectID:    sid,
		GrantedBy:    a.UserID,
		CreatedAt:    time.Now().UTC(),
	}
	if err := c.st.CreateResourceGrant(ctx, g); err != nil {
		if errors.Is(err, store.ErrConflict) {
			return nil, service.Conflict("share already exists")
		}
		return nil, service.Internal(err)
	}
	if err := c.Engine().WriteRelationships(ctx, []authz.RelationshipUpdate{{
		Op: authz.OpTouch,
		Relationship: authz.Relationship{
			Resource: authz.Resource{Type: resType, ID: resID},
			Relation: rel,
			Subject:  authz.UserSubject(sid),
		},
	}}); err != nil {
		_ = c.st.DeleteResourceGrant(ctx, g.ID)
		return nil, service.Internal(err)
	}
	gv := &GrantView{ResourceGrant: g}
	if subjectUser != nil {
		gv.SubjectEmail = subjectUser.Email
		gv.SubjectName = subjectUser.Name
	}
	return gv, nil
}

// RevokeResourceShare removes a user's share on a resource.
func (c *Checker) RevokeResourceShare(ctx context.Context, a service.Actor, resType, resID, grantID string) error {
	wsID, ownerID, err := c.resolveResourceMeta(ctx, resType, resID)
	if err != nil {
		return err
	}
	if !c.canManageResourceSharing(ctx, a, wsID, ownerID) {
		return service.Forbidden("only the resource owner or a permissions admin can revoke shares")
	}
	g, err := c.st.GetResourceGrant(ctx, grantID)
	if err != nil {
		if errors.Is(err, store.ErrNotFound) {
			return service.NotFound("share not found")
		}
		return service.Internal(err)
	}
	if g.ResourceType != resType || g.ResourceID != resID {
		return service.NotFound("share not found")
	}
	if err := c.Engine().WriteRelationships(ctx, []authz.RelationshipUpdate{{
		Op: authz.OpDelete,
		Relationship: authz.Relationship{
			Resource: authz.Resource{Type: g.ResourceType, ID: g.ResourceID},
			Relation: g.Relation,
			Subject:  authz.UserSubject(g.SubjectID),
		},
	}}); err != nil {
		return service.Internal(err)
	}
	return c.st.DeleteResourceGrant(ctx, g.ID)
}
