// Package access is the single place authorization is decided (EP-0010):
// every service asks the Checker instead of comparing user IDs. An
// actor's effective actions = workspace membership role ∩ key ceiling;
// no view → not_found, view but not the action → forbidden.
package access

import (
	"context"
	"errors"
	"strings"

	"calcside/cmd/calcside/internal/service"
	"calcside/internal/cloud"
	"calcside/internal/store"
	"calcside/internal/types"
)

// Action is one capability over an object, weakest to strongest.
type Action uint8

const (
	View Action = iota + 1
	Run
	Configure
	Manage
)

// shareActions maps a share role to the actions it grants on that one
// instance. Shares never give configure/manage and never reach other
// workspace objects.
var shareActions = map[types.Role]map[Action]bool{
	store.RoleViewer: {View: true},
	store.RoleEditor: {View: true, Run: true},
}

var roleActions = map[types.Role]map[Action]bool{
	store.RoleViewer: {View: true},
	store.RoleEditor: {View: true, Run: true, Configure: true},
	store.RoleOwner:  {View: true, Run: true, Configure: true, Manage: true},
}

// Checker decides every access question against the store.
type Checker struct {
	st store.Store
}

func New(st store.Store) *Checker {
	return &Checker{st: st}
}

// role returns the actor's membership role in wsID. a.UserID is always
// the acting user — for keys, the key's creator (auth resolves the
// principal's user from the key row).
func (c *Checker) role(ctx context.Context, a service.Actor, wsID string) (types.Role, error) {
	m, err := c.st.GetMember(ctx, wsID, a.UserID)
	if err != nil {
		return "", err
	}
	return m.Role, nil
}

// ceiling is the strongest action the actor may take: keys cap at Run
// (rule 5), view-only keys at View; sessions are uncapped.
func ceiling(a service.Actor) Action {
	if a.ViaKey() {
		if a.KeyViewOnly {
			return View
		}
		return Run
	}
	return Manage
}

// check resolves the actor's role in wsID once and applies the hidden
// vs forbidden rule. Keys live in exactly one workspace: any wsID other
// than a.WorkspaceID is invisible.
// interruptBound reports whether the actor is a key bound to an
// interrupt (int_…): those tokens are handed to external systems and
// are admitted on the resume route only — every other path is 404.
func interruptBound(a service.Actor) bool {
	return strings.HasPrefix(a.KeyBoundID, string(store.PrefixInterrupt))
}

func (c *Checker) check(ctx context.Context, a service.Actor, wsID string, act Action, hidden error) error {
	return c.checkCeiling(ctx, a, wsID, act, ceiling(a), hidden)
}

// checkNotSuspended denies effective access immediately when either the acting
// user or target workspace has been suspended by an operator.
func (c *Checker) checkNotSuspended(ctx context.Context, userID, wsID string) error {
	if userID != "" {
		if u, err := c.st.GetUser(ctx, userID); err == nil && u.SuspendedAt != nil {
			return service.Errf(types.ErrCodeTenantSuspended, "account suspended")
		}
	}
	if wsID != "" {
		if w, err := c.st.GetWorkspace(ctx, wsID); err == nil && w.SuspendedAt != nil {
			return service.Errf(types.ErrCodeTenantSuspended, "workspace suspended")
		}
	}
	return nil
}

// checkCeiling is check with an explicit key ceiling, for the one
// object a develop key may configure.
func (c *Checker) checkCeiling(ctx context.Context, a service.Actor, wsID string, act, ceil Action, hidden error) error {
	if interruptBound(a) {
		return hidden
	}
	if a.ViaKey() && a.WorkspaceID != wsID {
		return hidden
	}
	if err := c.checkNotSuspended(ctx, a.UserID, wsID); err != nil {
		return err
	}
	role, err := c.role(ctx, a, wsID)
	if err != nil {
		if errors.Is(err, store.ErrNotFound) {
			return hidden // not a member (or ws/user missing)
		}
		return service.Internal(err)
	}
	if act <= ceil && roleActions[role][act] {
		return nil
	}
	if roleActions[role][View] {
		return service.Forbidden("forbidden")
	}
	return hidden
}

// locate resolves ONLY the owning workspace ID and resource kind for a legacy
// unqualified ID without reading any tenant payload, spec, secret, or file.
func (c *Checker) locate(ctx context.Context, kind store.TenantResourceKind, id string, hidden error) (cloud.TenantScope, error) {
	loc, err := c.st.LocateTenantResource(ctx, kind, id)
	if err != nil {
		if errors.Is(err, store.ErrNotFound) {
			return cloud.TenantScope{}, hidden
		}
		return cloud.TenantScope{}, service.Internal(err)
	}
	scope, err := cloud.NewTenantScope(loc.WorkspaceID)
	if err != nil {
		return cloud.TenantScope{}, hidden
	}
	return scope, nil
}

// checkInstanceScope authorizes act on an instance using ONLY its owning
// workspace ID and instance ID before loading the instance payload.
func (c *Checker) checkInstanceScope(ctx context.Context, a service.Actor, wsID, instID string, act Action) error {
	hidden := service.NotFound("instance not found")
	if a.ViaKey() {
		return c.check(ctx, a, wsID, act, hidden)
	}
	if err := c.checkNotSuspended(ctx, a.UserID, wsID); err != nil {
		return err
	}
	role, err := c.role(ctx, a, wsID)
	if err == nil {
		if roleActions[role][act] {
			return nil
		}
		if roleActions[role][View] {
			return service.Forbidden("forbidden")
		}
		return hidden
	}
	if !errors.Is(err, store.ErrNotFound) {
		return service.Internal(err)
	}
	sh, serr := c.st.GetShare(ctx, wsID, instID, a.UserID)
	if serr != nil {
		if errors.Is(serr, store.ErrNotFound) {
			return hidden
		}
		return service.Internal(serr)
	}
	if shareActions[sh.Role][act] {
		return nil
	}
	return service.Forbidden("forbidden")
}

// InstanceCreate authorizes creating an instance in the workspace.
func (c *Checker) InstanceCreate(ctx context.Context, a service.Actor, wsID string) error {
	if a.HasWorkspaceACL() {
		if !a.KeyACL.Instances.Create {
			return service.Forbidden("forbidden")
		}
		return c.checkCeiling(ctx, a, wsID, Run, Run, service.NotFound("workspace not found"))
	}
	return c.Workspace(ctx, a, wsID, Run)
}

// ApplicationCreate authorizes creating an application in the workspace.
func (c *Checker) ApplicationCreate(ctx context.Context, a service.Actor, wsID string) error {
	if a.HasWorkspaceACL() {
		if !a.KeyACL.Applications.Create {
			return service.Forbidden("forbidden")
		}
		return c.checkCeiling(ctx, a, wsID, Configure, Configure, service.NotFound("workspace not found"))
	}
	return c.Workspace(ctx, a, wsID, Configure)
}

// Workspace checks act on a workspace itself.
func (c *Checker) Workspace(ctx context.Context, a service.Actor, wsID string, act Action) error {
	// Bound keys cannot create or change workspace objects.
	if a.KeyBoundID != "" && act > View {
		if err := c.check(ctx, a, wsID, View, service.NotFound("workspace not found")); err != nil {
			return err
		}
		return service.Forbidden("forbidden")
	}
	return c.check(ctx, a, wsID, act, service.NotFound("workspace not found"))
}

// Instance locates the instance's owning workspace through the narrow tenant
// locator, authorizes act in that workspace before loading any payload, and
// then reads the instance via workspace-scoped storage.
func (c *Checker) Instance(ctx context.Context, a service.Actor, id string, act Action) (*store.Instance, error) {
	if act > Run {
		// Manage/configure are workspace actions, not instance actions.
		return nil, service.Forbidden("forbidden")
	}
	hidden := service.NotFound("instance not found")
	// A bound key only ever sees the resource it is bound to.
	if a.KeyBoundID != "" && id != a.KeyBoundID {
		return nil, hidden
	}
	scope, err := c.locate(ctx, store.ResourceInstance, id, hidden)
	if err != nil {
		return nil, err
	}
	if a.HasWorkspaceACL() {
		allowed := act == View && a.KeyACL.Instances.View || act == Run && a.KeyACL.Instances.Run
		if !allowed {
			return nil, service.Forbidden("forbidden")
		}
		if err := c.checkCeiling(ctx, a, scope.WorkspaceID(), act, Run, hidden); err != nil {
			return nil, err
		}
	} else if err := c.checkInstanceScope(ctx, a, scope.WorkspaceID(), id, act); err != nil {
		return nil, err
	}
	in, err := c.st.GetInstance(ctx, scope.WorkspaceID(), id)
	if err != nil {
		if errors.Is(err, store.ErrNotFound) {
			return nil, hidden
		}
		return nil, service.Internal(err)
	}
	// A restricted key only ever sees instances it created.
	if a.Restricted() && in.KeyID != a.KeyID {
		return nil, hidden
	}
	return in, nil
}

// Delete checks Run on the instance but additionally forbids bound
// keys: the human owns the instance's lifetime.
func (c *Checker) Delete(ctx context.Context, a service.Actor, id string) (*store.Instance, error) {
	in, err := c.Instance(ctx, a, id, View)
	if err != nil {
		return nil, err
	}
	if a.KeyBoundID != "" {
		return nil, service.Forbidden("forbidden")
	}
	if a.HasWorkspaceACL() {
		if !a.KeyACL.Instances.Delete {
			return nil, service.Forbidden("forbidden")
		}
		return in, nil
	}
	if _, err := c.Instance(ctx, a, id, Run); err != nil {
		return nil, err
	}
	return in, nil
}

// Execution locates the execution's owning workspace, loads it via scoped
// storage, and checks view through its owning instance.
func (c *Checker) Execution(ctx context.Context, a service.Actor, id string) (*store.Execution, error) {
	hidden := service.NotFound("execution not found")
	scope, err := c.locate(ctx, store.ResourceExecution, id, hidden)
	if err != nil {
		return nil, err
	}
	if a.ViaKey() && a.WorkspaceID != scope.WorkspaceID() {
		return nil, hidden
	}
	ex, err := c.st.GetExecution(ctx, scope.WorkspaceID(), id)
	if err != nil {
		return nil, hidden
	}
	if _, err := c.Instance(ctx, a, ex.InstanceID, View); err != nil {
		return nil, hidden
	}
	return ex, nil
}

// Policy locates the policy's owning workspace, authorizes act before reading
// payload, and returns the policy via workspace-scoped storage.
func (c *Checker) Policy(ctx context.Context, a service.Actor, id string, act Action) (*store.Policy, error) {
	hidden := service.NotFound("policy not found")
	scope, err := c.locate(ctx, store.ResourcePolicy, id, hidden)
	if err != nil {
		return nil, err
	}
	if err := c.check(ctx, a, scope.WorkspaceID(), act, hidden); err != nil {
		return nil, err
	}
	pol, err := c.st.GetPolicy(ctx, scope.WorkspaceID(), id)
	if err != nil {
		return nil, hidden
	}
	return pol, nil
}

// LLMProvider locates the provider's owning workspace, authorizes act before
// reading config, and returns the provider via workspace-scoped storage.
func (c *Checker) LLMProvider(ctx context.Context, a service.Actor, id string, act Action) (*store.LLMProvider, error) {
	hidden := service.NotFound("llm provider not found")
	scope, err := c.locate(ctx, store.ResourceLLMProvider, id, hidden)
	if err != nil {
		return nil, err
	}
	if err := c.check(ctx, a, scope.WorkspaceID(), act, hidden); err != nil {
		return nil, err
	}
	p, err := c.st.GetLLMProvider(ctx, scope.WorkspaceID(), id)
	if err != nil {
		return nil, hidden
	}
	return p, nil
}

// Secret locates the secret's owning workspace, authorizes act before reading
// ciphertext, and returns the secret via workspace-scoped storage.
func (c *Checker) Secret(ctx context.Context, a service.Actor, id string, act Action) (*store.Secret, error) {
	hidden := service.NotFound("secret not found")
	scope, err := c.locate(ctx, store.ResourceSecret, id, hidden)
	if err != nil {
		return nil, err
	}
	if err := c.check(ctx, a, scope.WorkspaceID(), act, hidden); err != nil {
		return nil, err
	}
	sec, err := c.st.GetSecret(ctx, scope.WorkspaceID(), id)
	if err != nil {
		return nil, hidden
	}
	return sec, nil
}

// Key locates the key's owning workspace, authorizes act before reading metadata,
// and returns the key via workspace-scoped storage.
func (c *Checker) Key(ctx context.Context, a service.Actor, id string, act Action) (*store.APIKey, error) {
	hidden := service.NotFound("key not found")
	scope, err := c.locate(ctx, store.ResourceAPIKey, id, hidden)
	if err != nil {
		return nil, err
	}
	if err := c.check(ctx, a, scope.WorkspaceID(), act, hidden); err != nil {
		return nil, err
	}
	k, err := c.st.GetAPIKey(ctx, scope.WorkspaceID(), id)
	if err != nil {
		return nil, hidden
	}
	return k, nil
}

// SharedInstances lists instances shared with the session actor (keys
// get forbidden — shares are user-only).
func (c *Checker) SharedInstances(ctx context.Context, a service.Actor) ([]*store.Share, error) {
	if a.ViaKey() {
		return nil, service.Forbidden("keys cannot list shared instances")
	}
	return c.st.ListSharedInstances(ctx, a.UserID)
}

// Memberships lists the workspaces the actor can act in: all of a
// session's memberships, or the key's one workspace.
func (c *Checker) Memberships(ctx context.Context, a service.Actor) ([]*store.Membership, error) {
	if interruptBound(a) {
		return nil, service.NotFound("workspaces not found")
	}
	if a.ViaKey() {
		w, err := c.st.GetWorkspace(ctx, a.WorkspaceID)
		if err != nil {
			return nil, service.NotFound("workspace not found")
		}
		role, err := c.role(ctx, a, a.WorkspaceID)
		if err != nil {
			return nil, service.NotFound("workspace not found")
		}
		return []*store.Membership{{Workspace: w, Role: role}}, nil
	}
	return c.st.ListMemberships(ctx, a.UserID)
}

// Instances returns the store filter for the instances a may list:
// the actor's workspace, narrowed to key-created rows for a restricted
// key. A key bound to a non-instance resource lists nothing — no row
// ever carries its bound id.
func (c *Checker) Instances(ctx context.Context, a service.Actor) (store.InstanceFilter, error) {
	if interruptBound(a) {
		return store.InstanceFilter{}, service.NotFound("instances not found")
	}
	f := store.InstanceFilter{WorkspaceID: a.WorkspaceID}
	if a.HasWorkspaceACL() && !a.KeyACL.Instances.View {
		return store.InstanceFilter{}, service.Forbidden("forbidden")
	}
	if a.Restricted() {
		f.KeyID = a.KeyID
	}
	if a.KeyBoundID != "" {
		f.KeyInstanceID = a.KeyBoundID
	}
	return f, nil
}

// Application loads the draft row then applies the same workspace/key
// ceiling rules as instances. Restricted keys never see apps; a bound
// key only sees the app it is bound to — a key bound to an instance is
// hidden everywhere because no app carries its bound id. A full key
// may Run, a view-only key may View, a develop key may Configure its
// bound application, sessions Configure when they hold editor/owner.
func (c *Checker) Application(ctx context.Context, a service.Actor, id string, act Action) (*store.Application, error) {
	hidden := service.NotFound("application not found")
	if a.Restricted() || (a.KeyBoundID != "" && a.KeyBoundID != id) {
		return nil, hidden
	}
	scope, err := c.locate(ctx, store.ResourceApplication, id, hidden)
	if err != nil {
		return nil, err
	}
	if a.HasWorkspaceACL() {
		allowed := act == View && a.KeyACL.Applications.View ||
			act == Run && a.KeyACL.Applications.Invoke ||
			act == Configure && a.KeyACL.Applications.Edit
		if !allowed {
			return nil, service.Forbidden("forbidden")
		}
		if err := c.checkCeiling(ctx, a, scope.WorkspaceID(), act, Configure, hidden); err != nil {
			return nil, err
		}
	} else {
		ceil := ceiling(a)
		if a.KeyDevelop && a.KeyBoundID == id && !a.KeyViewOnly {
			ceil = Configure
		}
		if err := c.checkCeiling(ctx, a, scope.WorkspaceID(), act, ceil, hidden); err != nil {
			return nil, err
		}
	}
	row, err := c.st.GetApplication(ctx, scope.WorkspaceID(), id)
	if err != nil {
		if errors.Is(err, store.ErrNotFound) {
			return nil, hidden
		}
		return nil, service.Internal(err)
	}
	return row, nil
}

// ApplicationRelease authorizes changing what an application serves
// (publish, rollback) or deleting it: Configure, and never by API key —
// a develop key edits and tests the draft, the human ships it.
func (c *Checker) ApplicationRelease(ctx context.Context, a service.Actor, id string) (*store.Application, error) {
	row, err := c.Application(ctx, a, id, Configure)
	if err != nil {
		return nil, err
	}
	if a.ViaKey() {
		return nil, service.Forbidden("publish, rollback and delete require a console session")
	}
	return row, nil
}

// Applications returns the workspace-scoped list filter for the
// applications endpoint. Restricted keys and keys bound to a
// non-application resource get hidden; an application-bound key lists
// only its own application; callers append AfterID/Limit.
func (c *Checker) Applications(ctx context.Context, a service.Actor) (store.ApplicationFilter, error) {
	hidden := service.NotFound("applications not found")
	f := store.ApplicationFilter{WorkspaceID: a.WorkspaceID}
	switch {
	case a.Restricted():
		return store.ApplicationFilter{}, hidden
	case a.KeyBoundID != "":
		if !strings.HasPrefix(a.KeyBoundID, string(store.PrefixApplication)) {
			return store.ApplicationFilter{}, hidden
		}
		f.KeyApplicationID = a.KeyBoundID
	case a.HasWorkspaceACL() && !a.KeyACL.Applications.View:
		return store.ApplicationFilter{}, hidden
	}
	if err := c.check(ctx, a, a.WorkspaceID, View, hidden); err != nil {
		return store.ApplicationFilter{}, err
	}
	return f, nil
}

// Run loads the run and checks act through its owning application with
// the same rules as Application: a bound/restricted key sees nothing
// unless bound to that app.
func (c *Checker) Run(ctx context.Context, a service.Actor, id string, act Action) (*store.Run, error) {
	hidden := service.NotFound("run not found")
	if a.Restricted() {
		return nil, hidden
	}
	scope, err := c.locate(ctx, store.ResourceRun, id, hidden)
	if err != nil {
		return nil, err
	}
	if err := c.check(ctx, a, scope.WorkspaceID(), View, hidden); err != nil {
		return nil, err
	}
	r, err := c.st.GetRun(ctx, scope.WorkspaceID(), id)
	if err != nil {
		if errors.Is(err, store.ErrNotFound) {
			return nil, hidden
		}
		return nil, service.Internal(err)
	}
	if a.KeyBoundID != "" && a.KeyBoundID != r.ApplicationID {
		return nil, hidden
	}
	if act != View {
		if err := c.check(ctx, a, scope.WorkspaceID(), act, hidden); err != nil {
			return nil, err
		}
	}
	return r, nil
}

// Runs returns the list scope for an application's runs: View on the
// owning application decides.
func (c *Checker) Runs(ctx context.Context, a service.Actor, appID string) (*store.Application, error) {
	return c.Application(ctx, a, appID, View)
}

// Interrupt loads the interrupt and checks act through its owning
// application with the same rules as Application.
func (c *Checker) Interrupt(ctx context.Context, a service.Actor, id string, act Action) (*store.Interrupt, error) {
	hidden := service.NotFound("interrupt not found")
	if a.Restricted() {
		return nil, hidden
	}
	scope, err := c.locate(ctx, store.ResourceInterrupt, id, hidden)
	if err != nil {
		return nil, err
	}
	if err := c.check(ctx, a, scope.WorkspaceID(), View, hidden); err != nil {
		return nil, err
	}
	i, err := c.st.GetInterrupt(ctx, scope.WorkspaceID(), id)
	if err != nil {
		if errors.Is(err, store.ErrNotFound) {
			return nil, hidden
		}
		return nil, service.Internal(err)
	}
	if a.KeyBoundID != "" && a.KeyBoundID != i.ApplicationID {
		return nil, hidden
	}
	if act != View {
		if err := c.check(ctx, a, scope.WorkspaceID(), act, hidden); err != nil {
			return nil, err
		}
	}
	return i, nil
}

// Interrupts returns the workspace-scoped list filter for the
// interrupts inbox. Sessions need workspace View; a key bound to an
// application lists only that app's interrupts; any other bound or
// restricted key is hidden. Per-item can_resolve is computed by the
// service.
func (c *Checker) Interrupts(ctx context.Context, a service.Actor) (store.InterruptFilter, error) {
	hidden := service.NotFound("interrupts not found")
	f := store.InterruptFilter{WorkspaceID: a.WorkspaceID}
	switch {
	case a.Restricted():
		return store.InterruptFilter{}, hidden
	case a.KeyBoundID != "":
		if !strings.HasPrefix(a.KeyBoundID, string(store.PrefixApplication)) {
			return store.InterruptFilter{}, hidden
		}
		f.ApplicationID = a.KeyBoundID
	}
	if err := c.check(ctx, a, a.WorkspaceID, View, hidden); err != nil {
		return store.InterruptFilter{}, err
	}
	return f, nil
}

// InterruptToken reports whether the actor is the key bound to exactly
// this interrupt (its resume token) and loads the interrupt. Any other
// interrupt-bound key is hidden; ok=false means the caller must be
// authorized as a regular actor instead.
func (c *Checker) InterruptToken(ctx context.Context, a service.Actor, id string) (i *store.Interrupt, ok bool, err error) {
	hidden := service.NotFound("interrupt not found")
	if !interruptBound(a) {
		return nil, false, nil
	}
	if !a.ViaKey() || a.KeyBoundID != id {
		return nil, false, hidden
	}
	i, err = c.st.GetInterrupt(ctx, a.WorkspaceID, id)
	if err != nil {
		if errors.Is(err, store.ErrNotFound) {
			return nil, false, hidden
		}
		return nil, false, service.Internal(err)
	}
	return i, true, nil
}

// Module locates the module's owning workspace, authorizes act before reading
// source files, and returns the draft via workspace-scoped storage.
func (c *Checker) Module(ctx context.Context, a service.Actor, id string, act Action) (*store.Module, error) {
	hidden := service.NotFound("module not found")
	if a.Restricted() || a.KeyBoundID != "" {
		return nil, hidden
	}
	scope, err := c.locate(ctx, store.ResourceModule, id, hidden)
	if err != nil {
		return nil, err
	}
	if err := c.check(ctx, a, scope.WorkspaceID(), act, hidden); err != nil {
		return nil, err
	}
	row, err := c.st.GetModule(ctx, scope.WorkspaceID(), id)
	if err != nil {
		if errors.Is(err, store.ErrNotFound) {
			return nil, hidden
		}
		return nil, service.Internal(err)
	}
	return row, nil
}

// Modules returns the workspace-scoped list filter for the modules
// endpoint. Restricted and bound keys see nothing.
func (c *Checker) Modules(ctx context.Context, a service.Actor) (store.ModuleFilter, error) {
	if err := c.ModuleScope(ctx, a, View); err != nil {
		return store.ModuleFilter{}, err
	}
	return store.ModuleFilter{WorkspaceID: a.WorkspaceID}, nil
}

// ModuleScope authorizes collection-level module operations —
// create, validate, list — that have no per-module resource id.
// Restricted and resource-bound keys are invisible (not_found) just
// like per-module routes.
func (c *Checker) ModuleScope(ctx context.Context, a service.Actor, act Action) error {
	hidden := service.NotFound("module not found")
	if a.Restricted() || a.KeyBoundID != "" {
		return hidden
	}
	return c.check(ctx, a, a.WorkspaceID, act, hidden)
}
