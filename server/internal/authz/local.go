package authz

import (
	"context"
	"errors"

	"calcside/internal/store"
	"calcside/internal/types"
)

// LocalEngine is the default zero-dependency ReBAC evaluator backed
// directly by Calcside's store (workspace memberships + instance shares +
// fine-grained resource_grants). It mirrors schema.zed semantics 1:1.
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
	return nil
}

func (e *LocalEngine) resourceVisibility(ctx context.Context, res Resource) string {
	v, err := e.st.GetResourceVisibility(ctx, res.Type, res.ID)
	if err != nil || v == nil || v.Visibility == "" {
		return store.VisibilityPrivate
	}
	return v.Visibility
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
		if workspaceRoleAllows(role, req.Permission) {
			return true, nil
		}
		return e.checkGrant(ctx, req.Resource, userID, req.Permission)

	case ResourceInstance:
		in, err := e.st.GetInstance(ctx, req.Resource.ID)
		if err != nil {
			if errors.Is(err, store.ErrNotFound) {
				return false, nil
			}
			return false, err
		}
		// Creator always has full access to their own private instance.
		if in.UserID == userID {
			return true, nil
		}
		role, err := e.workspaceRole(ctx, in.WorkspaceID, userID)
		if err != nil {
			return false, err
		}
		// Workspace owners retain governance access; other members require
		// workspace-open visibility OR explicit share/grant.
		vis := e.resourceVisibility(ctx, req.Resource)
		if role == store.RoleOwner || ((vis == store.VisibilityWorkspace || vis == store.VisibilityPublic) && workspaceRoleAllowsInstance(role, req.Permission)) {
			if workspaceRoleAllowsInstance(role, req.Permission) {
				return true, nil
			}
		}
		if vis == store.VisibilityPublic && req.Permission == PermView {
			return true, nil
		}
		sh, serr := e.st.GetShare(ctx, in.ID, userID)
		if serr == nil && sh != nil {
			if sh.Role == store.RoleEditor && (req.Permission == PermView || req.Permission == PermRun || req.Permission == PermWriteFiles) {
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
		// Creator always has full access to their own private application.
		if app.UserID == userID {
			return true, nil
		}
		role, err := e.workspaceRole(ctx, app.WorkspaceID, userID)
		if err != nil {
			return false, err
		}
		vis := e.resourceVisibility(ctx, req.Resource)
		if role == store.RoleOwner || ((vis == store.VisibilityWorkspace || vis == store.VisibilityPublic) && workspaceRoleAllowsApp(role, req.Permission)) {
			if workspaceRoleAllowsApp(role, req.Permission) {
				return true, nil
			}
		}
		if vis == store.VisibilityPublic && (req.Permission == PermView || req.Permission == PermInvoke || req.Permission == PermRun) {
			return true, nil
		}
		// Workspace-level release_manager grants publish/deploy on open/shared apps.
		if (vis == store.VisibilityWorkspace || vis == store.VisibilityPublic) && (req.Permission == PermPublish || req.Permission == PermDeploy) {
			if ok, _ := e.checkGrant(ctx, Resource{Type: ResourceWorkspace, ID: app.WorkspaceID}, userID, PermPublish); ok {
				return true, nil
			}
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
		if req.Permission == PermConfigure {
			if ok, _ := e.checkGrant(ctx, Resource{Type: ResourceWorkspace, ID: env.WorkspaceID}, userID, PermManageEnvironments); ok {
				return true, nil
			}
		}
		if req.Permission == PermDeploy {
			if ok, _ := e.checkGrant(ctx, Resource{Type: ResourceWorkspace, ID: env.WorkspaceID}, userID, PermPublish); ok {
				return true, nil
			}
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
		if req.Permission == PermConfigure || req.Permission == PermManage {
			if ok, _ := e.checkGrant(ctx, Resource{Type: ResourceWorkspace, ID: conn.WorkspaceID}, userID, PermManageConnections); ok {
				return true, nil
			}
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
		if req.Permission == PermConfigure || req.Permission == PermManage {
			if ok, _ := e.checkGrant(ctx, Resource{Type: ResourceWorkspace, ID: sec.WorkspaceID}, userID, PermManageSecrets); ok {
				return true, nil
			}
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
		if workspaceRoleAllowsResource(role, req.Permission) {
			return true, nil
		}
		if req.Permission == PermConfigure || req.Permission == PermManage {
			if ok, _ := e.checkGrant(ctx, Resource{Type: ResourceWorkspace, ID: pol.WorkspaceID}, userID, PermManagePolicies); ok {
				return true, nil
			}
		}
		return e.checkGrant(ctx, req.Resource, userID, req.Permission)

	case ResourceLLMProvider:
		prov, err := e.st.GetLLMProvider(ctx, req.Resource.ID)
		if err != nil {
			if errors.Is(err, store.ErrNotFound) {
				return false, nil
			}
			return false, err
		}
		role, err := e.workspaceRole(ctx, prov.WorkspaceID, userID)
		if err != nil {
			return false, err
		}
		if workspaceRoleAllowsResource(role, req.Permission) {
			return true, nil
		}
		if req.Permission == PermManage || req.Permission == PermConfigure {
			if ok, _ := e.checkGrant(ctx, Resource{Type: ResourceWorkspace, ID: prov.WorkspaceID}, userID, PermManageLLMProviders); ok {
				return true, nil
			}
		}
		return e.checkGrant(ctx, req.Resource, userID, req.Permission)

	case ResourceModule:
		mod, err := e.st.GetModule(ctx, req.Resource.ID)
		if err != nil {
			if errors.Is(err, store.ErrNotFound) {
				return false, nil
			}
			return false, err
		}
		role, err := e.workspaceRole(ctx, mod.WorkspaceID, userID)
		if err != nil {
			return false, err
		}
		if workspaceRoleAllowsResource(role, req.Permission) {
			return true, nil
		}
		if ok, _ := e.checkGrant(ctx, Resource{Type: ResourceWorkspace, ID: mod.WorkspaceID}, userID, PermManageModules); ok {
			return true, nil
		}
		return e.checkGrant(ctx, req.Resource, userID, req.Permission)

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
		switch perm {
		case PermManage, PermManageSettings, PermManageMembers, PermManageGrants, PermManageComputeQuota:
			return false
		default:
			return true
		}
	case store.RoleViewer:
		switch perm {
		case PermView, PermViewCompute, PermViewSecrets, PermViewLLMProviders, PermViewPolicies, PermViewModules:
			return true
		default:
			return false
		}
	default:
		return false
	}
}

func workspaceRoleAllowsInstance(role types.Role, perm Permission) bool {
	switch role {
	case store.RoleOwner, store.RoleEditor:
		return perm == PermView || perm == PermRun || perm == PermWriteFiles || perm == PermShare || perm == PermDelete
	case store.RoleViewer:
		return perm == PermView
	default:
		return false
	}
}

func workspaceRoleAllowsApp(role types.Role, perm Permission) bool {
	switch role {
	case store.RoleOwner, store.RoleEditor:
		return perm == PermView || perm == PermEdit || perm == PermConfigure || perm == PermPublish || perm == PermDeploy || perm == PermInvoke || perm == PermRun || perm == PermManageTriggers || perm == PermDelete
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
		return perm == PermView || perm == PermUse || perm == PermEdit || perm == PermPublish || perm == PermConfigure || perm == PermManage || perm == PermDelete
	case store.RoleViewer:
		return perm == PermView
	default:
		return false
	}
}

func relationGrantsPerm(resourceType, rel string, perm Permission) bool {
	switch resourceType {
	case ResourceWorkspace:
		if perm == PermView || perm == PermViewCompute {
			return ValidRelationForResource(ResourceWorkspace, rel)
		}
		switch rel {
		case "iam_admin":
			return perm == PermManageGrants || perm == PermManageMembers || perm == PermManageAPIKeys || perm == PermViewAudit
		case "env_admin":
			return perm == PermManageEnvironments
		case "compute_admin":
			return perm == PermManageComputeQuota
		case "sec_admin":
			return perm == PermViewSecrets || perm == PermManageSecrets
		case "ext_admin":
			return perm == PermManageExtensions || perm == PermManageConnections
		case "llm_admin":
			return perm == PermViewLLMProviders || perm == PermManageLLMProviders
		case "policy_admin":
			return perm == PermViewPolicies || perm == PermManagePolicies
		case "module_admin":
			return perm == PermViewModules || perm == PermManageModules
		case "app_creator":
			return perm == PermCreateApplication
		case "notebook_creator":
			return perm == PermCreateInstance
		case "release_manager":
			return perm == PermPublish || perm == PermDeploy
		case "auditor":
			return perm == PermViewAudit
		case "approver":
			return perm == PermResolveInterrupt
		}
	case ResourceApplication:
		switch rel {
		case "app_admin":
			return perm == PermView || perm == PermEdit || perm == PermConfigure || perm == PermPublish || perm == PermDeploy || perm == PermInvoke || perm == PermRun || perm == PermManageTriggers || perm == PermDelete
		case "app_editor":
			return perm == PermView || perm == PermEdit || perm == PermConfigure || perm == PermPublish || perm == PermDeploy || perm == PermInvoke || perm == PermRun || perm == PermManageTriggers
		case "app_developer":
			return perm == PermView || perm == PermEdit || perm == PermConfigure || perm == PermInvoke || perm == PermRun
		case "app_releaser":
			return perm == PermView || perm == PermPublish || perm == PermDeploy || perm == PermInvoke || perm == PermRun || perm == PermManageTriggers
		case "app_invoker":
			return perm == PermView || perm == PermRun || perm == PermInvoke
		case "app_viewer":
			return perm == PermView
		}
	case ResourceEnvironment:
		switch rel {
		case "env_admin":
			return perm == PermView || perm == PermConfigure || perm == PermDeploy
		case "env_deployer":
			return perm == PermView || perm == PermDeploy
		case "env_viewer":
			return perm == PermView
		}
	case ResourceConnection:
		switch rel {
		case "conn_admin", "conn_editor":
			return perm == PermView || perm == PermUse || perm == PermConfigure || perm == PermManage
		case "conn_user":
			return perm == PermView || perm == PermUse
		case "conn_viewer":
			return perm == PermView
		}
	case ResourceInstance:
		switch rel {
		case "share_editor":
			return perm == PermView || perm == PermRun || perm == PermWriteFiles
		case "share_viewer":
			return perm == PermView
		}
	case ResourceSecret:
		switch rel {
		case "secret_admin":
			return perm == PermView || perm == PermUse || perm == PermConfigure || perm == PermManage
		case "secret_user":
			return perm == PermView || perm == PermUse
		case "secret_viewer":
			return perm == PermView
		}
	case ResourceLLMProvider:
		if rel == "llm_admin" {
			return perm == PermView || perm == PermUse || perm == PermManage
		}
	case ResourcePolicy:
		if rel == "policy_admin" {
			return perm == PermView || perm == PermConfigure || perm == PermManage
		}
	case ResourceModule:
		switch rel {
		case "module_editor":
			return perm == PermView || perm == PermEdit
		case "module_publisher":
			return perm == PermView || perm == PermPublish
		}
	}
	return false
}
