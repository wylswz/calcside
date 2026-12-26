package authz

import (
	"context"
	"errors"

	"calcside/internal/store"
	"calcside/internal/types"
)

// LocalEngine is the default zero-dependency ReBAC evaluator backed
// directly by Calcside's store (workspace memberships + instance shares +
// fine-grained resource_grants). It implements the exact same semantics
// as schema.zed so switching between LocalEngine and SpiceDBEngine
// preserves identical authorization decisions.
type LocalEngine struct {
	st store.Store
}

func NewLocalEngine(st store.Store) *LocalEngine {
	return &LocalEngine{st: st}
}

func (e *LocalEngine) Name() string                 { return "local" }
func (e *LocalEngine) Health(context.Context) error { return nil }
func (e *LocalEngine) Close() error                 { return nil }
func (e *LocalEngine) WriteRelationships(context.Context, []RelationshipUpdate) error {
	// LocalEngine reads directly from authoritative store tables.
	return nil
}

func (e *LocalEngine) Check(ctx context.Context, req CheckRequest) (bool, error) {
	if req.Subject.Type != SubjectUser || req.Subject.ID == "" || req.Resource.ID == "" {
		return false, nil
	}
	userID := req.Subject.ID
	switch req.Resource.Type {
	case ResourceWorkspace:
		role, err := e.workspaceRole(ctx, req.Resource.ID, userID)
		if err != nil {
			return false, err
		}
		return workspaceRoleAllows(role, req.Permission), nil

	case ResourceInstance:
		in, err := e.st.GetInstance(ctx, req.Resource.ID)
		if err != nil {
			if errors.Is(err, store.ErrNotFound) {
				return false, nil
			}
			return false, err
		}
		role, err := e.workspaceRole(ctx, in.WorkspaceID, userID)
		if err != nil {
			return false, err
		}
		if workspaceRoleAllowsInstance(role, req.Permission) {
			return true, nil
		}
		sh, serr := e.st.GetShare(ctx, in.ID, userID)
		if serr == nil && sh != nil {
			if sh.Role == store.RoleEditor && (req.Permission == PermView || req.Permission == PermRun) {
				return true, nil
			}
			if sh.Role == store.RoleViewer && req.Permission == PermView {
				return true, nil
			}
		}
		return e.checkGrant(ctx, req.Resource, userID, req.Permission)

	case ResourceApplication:
		app, err := e.st.GetApplication(ctx, req.Resource.ID)
		if err != nil {
			if errors.Is(err, store.ErrNotFound) {
				return false, nil
			}
			return false, err
		}
		role, err := e.workspaceRole(ctx, app.WorkspaceID, userID)
		if err != nil {
			return false, err
		}
		if workspaceRoleAllowsApp(role, req.Permission) {
			return true, nil
		}
		return e.checkGrant(ctx, req.Resource, userID, req.Permission)

	case ResourceEnvironment:
		env, err := e.st.GetEnvironment(ctx, req.Resource.ID)
		if err != nil {
			if errors.Is(err, store.ErrNotFound) {
				return false, nil
			}
			return false, err
		}
		role, err := e.workspaceRole(ctx, env.WorkspaceID, userID)
		if err != nil {
			return false, err
		}
		if workspaceRoleAllowsEnv(role, req.Permission) {
			return true, nil
		}
		return e.checkGrant(ctx, req.Resource, userID, req.Permission)

	case ResourceConnection:
		conn, err := e.st.GetExtensionConnection(ctx, req.Resource.ID)
		if err != nil {
			if errors.Is(err, store.ErrNotFound) {
				return false, nil
			}
			return false, err
		}
		role, err := e.workspaceRole(ctx, conn.WorkspaceID, userID)
		if err != nil {
			return false, err
		}
		if workspaceRoleAllowsResource(role, req.Permission) {
			return true, nil
		}
		return e.checkGrant(ctx, req.Resource, userID, req.Permission)

	case ResourceSecret:
		sec, err := e.st.GetSecret(ctx, req.Resource.ID)
		if err != nil {
			if errors.Is(err, store.ErrNotFound) {
				return false, nil
			}
			return false, err
		}
		role, err := e.workspaceRole(ctx, sec.WorkspaceID, userID)
		if err != nil {
			return false, err
		}
		if workspaceRoleAllowsResource(role, req.Permission) {
			return true, nil
		}
		return e.checkGrant(ctx, req.Resource, userID, req.Permission)

	case ResourcePolicy:
		pol, err := e.st.GetPolicy(ctx, req.Resource.ID)
		if err != nil {
			if errors.Is(err, store.ErrNotFound) {
				return false, nil
			}
			return false, err
		}
		role, err := e.workspaceRole(ctx, pol.WorkspaceID, userID)
		if err != nil {
			return false, err
		}
		return workspaceRoleAllowsResource(role, req.Permission), nil

	default:
		return false, nil
	}
}

func (e *LocalEngine) BatchCheck(ctx context.Context, reqs []CheckRequest) ([]bool, error) {
	out := make([]bool, len(reqs))
	for i, r := range reqs {
		ok, err := e.Check(ctx, r)
		if err != nil {
			return nil, err
		}
		out[i] = ok
	}
	return out, nil
}

func (e *LocalEngine) LookupResources(ctx context.Context, subject Subject, perm Permission, resourceType string) ([]string, error) {
	if subject.Type != SubjectUser || subject.ID == "" {
		return nil, nil
	}
	grants, err := e.st.ListSubjectResourceGrants(ctx, subject.ID, resourceType)
	if err != nil {
		return nil, err
	}
	seen := map[string]bool{}
	var ids []string
	for _, g := range grants {
		if relationGrantsPerm(g.ResourceType, g.Relation, perm) && !seen[g.ResourceID] {
			seen[g.ResourceID] = true
			ids = append(ids, g.ResourceID)
		}
	}
	return ids, nil
}

func (e *LocalEngine) workspaceRole(ctx context.Context, wsID, userID string) (types.Role, error) {
	m, err := e.st.GetMember(ctx, wsID, userID)
	if err != nil {
		if errors.Is(err, store.ErrNotFound) {
			return "", nil
		}
		return "", err
	}
	return m.Role, nil
}

func (e *LocalEngine) checkGrant(ctx context.Context, res Resource, userID string, perm Permission) (bool, error) {
	grants, err := e.st.ListResourceGrantsByResource(ctx, res.Type, res.ID)
	if err != nil {
		return false, err
	}
	for _, g := range grants {
		if g.SubjectID == userID && relationGrantsPerm(res.Type, g.Relation, perm) {
			return true, nil
		}
	}
	return false, nil
}

func workspaceRoleAllows(role types.Role, perm Permission) bool {
	switch role {
	case store.RoleOwner:
		return true
	case store.RoleEditor:
		return perm == PermView || perm == PermRun || perm == PermConfigure || perm == PermDeploy || perm == PermInvoke || perm == PermManageTriggers
	case store.RoleViewer:
		return perm == PermView
	default:
		return false
	}
}

func workspaceRoleAllowsInstance(role types.Role, perm Permission) bool {
	switch role {
	case store.RoleOwner, store.RoleEditor:
		return perm == PermView || perm == PermRun || perm == PermDelete
	case store.RoleViewer:
		return perm == PermView
	default:
		return false
	}
}

func workspaceRoleAllowsApp(role types.Role, perm Permission) bool {
	switch role {
	case store.RoleOwner, store.RoleEditor:
		return perm == PermView || perm == PermRun || perm == PermInvoke || perm == PermConfigure || perm == PermDeploy || perm == PermManageTriggers
	case store.RoleViewer:
		return perm == PermView
	default:
		return false
	}
}

func workspaceRoleAllowsEnv(role types.Role, perm Permission) bool {
	switch role {
	case store.RoleOwner, store.RoleEditor:
		return perm == PermView || perm == PermDeploy || perm == PermConfigure
	case store.RoleViewer:
		return perm == PermView
	default:
		return false
	}
}

func workspaceRoleAllowsResource(role types.Role, perm Permission) bool {
	switch role {
	case store.RoleOwner, store.RoleEditor:
		return perm == PermView || perm == PermConfigure
	case store.RoleViewer:
		return perm == PermView
	default:
		return false
	}
}

func relationGrantsPerm(resourceType, rel string, perm Permission) bool {
	switch resourceType {
	case ResourceApplication:
		switch rel {
		case "app_editor":
			return perm == PermView || perm == PermRun || perm == PermInvoke || perm == PermConfigure || perm == PermDeploy || perm == PermManageTriggers
		case "app_invoker":
			return perm == PermView || perm == PermRun || perm == PermInvoke
		case "app_viewer":
			return perm == PermView
		}
	case ResourceEnvironment:
		switch rel {
		case "env_deployer":
			return perm == PermView || perm == PermDeploy
		case "env_viewer":
			return perm == PermView
		}
	case ResourceConnection:
		switch rel {
		case "conn_editor":
			return perm == PermView || perm == PermConfigure
		case "conn_viewer":
			return perm == PermView
		}
	case ResourceInstance:
		switch rel {
		case "share_editor":
			return perm == PermView || perm == PermRun
		case "share_viewer":
			return perm == PermView
		}
	case ResourceSecret:
		if rel == "secret_viewer" {
			return perm == PermView
		}
	}
	return false
}
