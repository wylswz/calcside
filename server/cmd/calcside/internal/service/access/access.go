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
	"calcside/internal/authz"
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

// Checker decides every access question against the store and
// pluggable fine-grained authorization engine (Local ReBAC or SpiceDB).
type Checker struct {
	st  store.Store
	eng authz.Engine
}

func New(st store.Store) *Checker {
	return &Checker{st: st, eng: authz.NewLocalEngine(st)}
}

// NewWithEngine constructs a Checker backed by an explicit authz.Engine
// (e.g. SpiceDBEngine or LocalEngine). If eng is nil, it falls back to
// the embedded LocalEngine.
func NewWithEngine(st store.Store, eng authz.Engine) *Checker {
	if eng == nil {
		eng = authz.NewLocalEngine(st)
	}
	return &Checker{st: st, eng: eng}
}

// Engine returns the active fine-grained authorization engine.
func (c *Checker) Engine() authz.Engine {
	if c.eng == nil {
		return authz.NewLocalEngine(c.st)
	}
	return c.eng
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

// checkCeiling is check with an explicit key ceiling, for the one
// object a develop key may configure.
func (c *Checker) checkCeiling(ctx context.Context, a service.Actor, wsID string, act, ceil Action, hidden error) error {
	if interruptBound(a) {
		return hidden
	}
	if a.ViaKey() && a.WorkspaceID != wsID {
		return hidden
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

// checkInstance authorizes act on an instance: membership decides for
// members (a member's role wins over any share); a non-member session
// actor falls back to their share on that instance; keys never follow
// shares.
func (c *Checker) checkInstance(ctx context.Context, a service.Actor, in *store.Instance, act Action) error {
	hidden := service.NotFound("instance not found")
	if a.ViaKey() {
		return c.check(ctx, a, in.WorkspaceID, act, hidden)
	}
	role, err := c.role(ctx, a, in.WorkspaceID)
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
	sh, serr := c.st.GetShare(ctx, in.ID, a.UserID)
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
	if err := c.Workspace(ctx, a, wsID, Run); err != nil {
		if !a.ViaKey() {
			if aerr := c.Authorize(ctx, a, authz.Resource{Type: authz.ResourceWorkspace, ID: wsID}, authz.PermCreateInstance, service.NotFound("workspace not found")); aerr == nil {
				return nil
			}
		}
		return err
	}
	return nil
}

// ApplicationCreate authorizes creating an application in the workspace.
func (c *Checker) ApplicationCreate(ctx context.Context, a service.Actor, wsID string) error {
	if a.HasWorkspaceACL() {
		if !a.KeyACL.Applications.Create {
			return service.Forbidden("forbidden")
		}
		return c.checkCeiling(ctx, a, wsID, Configure, Configure, service.NotFound("workspace not found"))
	}
	if err := c.Workspace(ctx, a, wsID, Configure); err != nil {
		if !a.ViaKey() {
			if aerr := c.Authorize(ctx, a, authz.Resource{Type: authz.ResourceWorkspace, ID: wsID}, authz.PermCreateApplication, service.NotFound("workspace not found")); aerr == nil {
				return nil
			}
		}
		return err
	}
	return nil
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

// Instance loads the instance and checks act in ITS workspace, so a
// member addressing a team instance by ID is authorized even when the
// request resolved a different (e.g. personal) workspace.
func (c *Checker) Instance(ctx context.Context, a service.Actor, id string, act Action) (*store.Instance, error) {
	if act > Run {
		// Manage/configure are workspace actions, not instance actions.
		return nil, service.Forbidden("forbidden")
	}
	in, err := c.st.GetInstance(ctx, id)
	if err != nil {
		return nil, service.NotFound("instance not found")
	}
	// A restricted key only ever sees instances it created.
	if a.Restricted() && in.KeyID != a.KeyID {
		return nil, service.NotFound("instance not found")
	}
	// A bound key only ever sees the resource it is bound to.
	if a.KeyBoundID != "" && in.ID != a.KeyBoundID {
		return nil, service.NotFound("instance not found")
	}
	if a.HasWorkspaceACL() {
		allowed := act == View && a.KeyACL.Instances.View || act == Run && a.KeyACL.Instances.Run
		if !allowed {
			return nil, service.Forbidden("forbidden")
		}
		if err := c.checkCeiling(ctx, a, in.WorkspaceID, act, Run, service.NotFound("instance not found")); err != nil {
			return nil, err
		}
		return in, nil
	}
	if err := c.checkInstance(ctx, a, in, act); err != nil {
		return nil, err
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

// Execution loads the execution and checks view through its instance.
func (c *Checker) Execution(ctx context.Context, a service.Actor, id string) (*store.Execution, error) {
	ex, err := c.st.GetExecution(ctx, id)
	if err != nil {
		return nil, service.NotFound("execution not found")
	}
	if _, err := c.Instance(ctx, a, ex.InstanceID, View); err != nil {
		return nil, service.NotFound("execution not found")
	}
	return ex, nil
}

// Policy loads the policy and checks act in its workspace.
func (c *Checker) Policy(ctx context.Context, a service.Actor, id string, act Action) (*store.Policy, error) {
	pol, err := c.st.GetPolicy(ctx, id)
	if err != nil {
		return nil, service.NotFound("policy not found")
	}
	if err := c.check(ctx, a, pol.WorkspaceID, act, service.NotFound("policy not found")); err != nil {
		return nil, err
	}
	return pol, nil
}

// LLMProvider loads the provider and checks act in its workspace.
func (c *Checker) LLMProvider(ctx context.Context, a service.Actor, id string, act Action) (*store.LLMProvider, error) {
	p, err := c.st.GetLLMProvider(ctx, id)
	if err != nil {
		return nil, service.NotFound("llm provider not found")
	}
	if err := c.check(ctx, a, p.WorkspaceID, act, service.NotFound("llm provider not found")); err != nil {
		return nil, err
	}
	return p, nil
}

// ExtensionConnection loads the connection and checks act in its workspace.
func (c *Checker) ExtensionConnection(ctx context.Context, a service.Actor, id string, act Action) (*store.ExtensionConnection, error) {
	conn, err := c.st.GetExtensionConnection(ctx, id)
	if err != nil {
		return nil, service.NotFound("connection not found")
	}
	if err := c.check(ctx, a, conn.WorkspaceID, act, service.NotFound("connection not found")); err != nil {
		return nil, err
	}
	return conn, nil
}

// Secret loads the secret and checks act in its workspace.
func (c *Checker) Secret(ctx context.Context, a service.Actor, id string, act Action) (*store.Secret, error) {
	sec, err := c.st.GetSecret(ctx, id)
	if err != nil {
		return nil, service.NotFound("secret not found")
	}
	if err := c.check(ctx, a, sec.WorkspaceID, act, service.NotFound("secret not found")); err != nil {
		return nil, err
	}
	return sec, nil
}

// Key loads the key and checks act in its workspace.
func (c *Checker) Key(ctx context.Context, a service.Actor, id string, act Action) (*store.APIKey, error) {
	k, err := c.st.GetAPIKey(ctx, id)
	if err != nil {
		return nil, service.NotFound("key not found")
	}
	if err := c.check(ctx, a, k.WorkspaceID, act, service.NotFound("key not found")); err != nil {
		return nil, err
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
	row, err := c.st.GetApplication(ctx, id)
	if err != nil {
		if errors.Is(err, store.ErrNotFound) {
			return nil, hidden
		}
		return nil, service.Internal(err)
	}
	if a.HasWorkspaceACL() {
		allowed := act == View && a.KeyACL.Applications.View ||
			act == Run && a.KeyACL.Applications.Invoke ||
			act == Configure && a.KeyACL.Applications.Edit
		if !allowed {
			return nil, service.Forbidden("forbidden")
		}
		if err := c.checkCeiling(ctx, a, row.WorkspaceID, act, Configure, hidden); err != nil {
			return nil, err
		}
		return row, nil
	}
	ceil := ceiling(a)
	if a.KeyDevelop && a.KeyBoundID == id && !a.KeyViewOnly {
		ceil = Configure
	}
	if err := c.checkCeiling(ctx, a, row.WorkspaceID, act, ceil, hidden); err != nil {
		// Fall back to fine-grained resource-level ReBAC grants (Local or SpiceDB)
		// for non-key session actors so least-privilege grants work without
		// escalating workspace-wide role.
		if !a.ViaKey() {
			if aerr := c.Authorize(ctx, a, authz.Resource{Type: authz.ResourceApplication, ID: row.ID}, actionToPerm(act), hidden); aerr == nil {
				return row, nil
			}
		}
		return nil, err
	}
	return row, nil
}

// ApplicationRelease authorizes changing what an application serves
// (publish, rollback) or deleting it: requires application:publish (never
// by API key — a develop key edits and tests the draft, the human ships it).
func (c *Checker) ApplicationRelease(ctx context.Context, a service.Actor, id string) (*store.Application, error) {
	if a.ViaKey() {
		return nil, service.Forbidden("publish, rollback and delete require a console session")
	}
	hidden := service.NotFound("application not found")
	row, err := c.st.GetApplication(ctx, id)
	if err != nil {
		if errors.Is(err, store.ErrNotFound) {
			return nil, hidden
		}
		return nil, service.Internal(err)
	}
	if err := c.Authorize(ctx, a, authz.Resource{Type: authz.ResourceApplication, ID: row.ID}, authz.PermPublish, hidden); err != nil {
		return nil, err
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
	r, err := c.st.GetRun(ctx, id)
	if err != nil {
		if errors.Is(err, store.ErrNotFound) {
			return nil, hidden
		}
		return nil, service.Internal(err)
	}
	if a.KeyBoundID != "" && a.KeyBoundID != r.ApplicationID {
		return nil, hidden
	}
	if err := c.check(ctx, a, r.WorkspaceID, act, hidden); err != nil {
		return nil, err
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
	i, err := c.st.GetInterrupt(ctx, id)
	if err != nil {
		if errors.Is(err, store.ErrNotFound) {
			return nil, hidden
		}
		return nil, service.Internal(err)
	}
	if a.KeyBoundID != "" && a.KeyBoundID != i.ApplicationID {
		return nil, hidden
	}
	if err := c.check(ctx, a, i.WorkspaceID, act, hidden); err != nil {
		return nil, err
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
	i, err = c.st.GetInterrupt(ctx, id)
	if err != nil {
		if errors.Is(err, store.ErrNotFound) {
			return nil, false, hidden
		}
		return nil, false, service.Internal(err)
	}
	return i, true, nil
}

// Module loads the module draft row and checks act in ITS workspace.
// Modules carry no credentials, but they are authoring content: every
// restricted or resource-bound key is invisible (not_found) on all
// module operations, including list, create and validate.
func (c *Checker) Module(ctx context.Context, a service.Actor, id string, act Action) (*store.Module, error) {
	hidden := service.NotFound("module not found")
	if a.Restricted() || a.KeyBoundID != "" {
		return nil, hidden
	}
	row, err := c.st.GetModule(ctx, id)
	if err != nil {
		if errors.Is(err, store.ErrNotFound) {
			return nil, hidden
		}
		return nil, service.Internal(err)
	}
	if err := c.check(ctx, a, row.WorkspaceID, act, hidden); err != nil {
		return nil, err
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
