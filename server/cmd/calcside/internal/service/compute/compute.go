// Package compute manages workspace Environments, standardized compute
// Engine Profiles, tenant/workspace Quotas, and Application Deployments.
package compute

import (
	"context"
	"crypto/rand"
	"encoding/hex"
	"errors"
	"fmt"
	"regexp"
	"slices"
	"strings"
	"time"

	"calcside/cmd/calcside/internal/service"
	"calcside/cmd/calcside/internal/service/access"
	"calcside/internal/authz"
	"calcside/internal/engine"
	"calcside/internal/store"
	"calcside/internal/types"
)

const (
	DefaultMaxEngineUnits = 16
	DefaultMaxDeployments = 20
	DefaultMaxInstances   = 20
)

var envNameRe = regexp.MustCompile(`^[a-z0-9][a-z0-9_-]{0,47}$`)

// Service coordinates Environments, Engine Profiles, Workspace Quotas, and
// Application Deployments.
type Service struct {
	store  store.Store
	access *access.Checker
	now    func() time.Time
}

func New(st store.Store, acc *access.Checker, now func() time.Time) *Service {
	if now == nil {
		now = time.Now
	}
	return &Service{store: st, access: acc, now: now}
}

// Profiles returns the catalog of standardized compute engine sizes.
func (s *Service) Profiles() []engine.Profile {
	return engine.Profiles()
}

// CreateEnvironmentInput creates a workspace environment.
type CreateEnvironmentInput struct {
	WorkspaceID        string
	Name               string
	Kind               store.EnvironmentKind
	Description        string
	EnvVars            map[string]string
	ConnectionBindings map[string]string
	Policies           []string
	AllowedEngineSizes []string
	DefaultEngineSize  string
}

// UpdateEnvironmentInput updates a workspace environment.
type UpdateEnvironmentInput struct {
	Name               *string
	Kind               *store.EnvironmentKind
	Description        *string
	EnvVars            map[string]string
	ConnectionBindings map[string]string
	Policies           []string
	AllowedEngineSizes []string
	DefaultEngineSize  *string
}

// QuotaStatus combines configured workspace quota ceilings with live usage.
type QuotaStatus struct {
	WorkspaceID       string    `json:"workspace_id"`
	MaxEngineUnits    int       `json:"max_engine_units"`
	UsedEngineUnits   int       `json:"used_engine_units"`
	MaxDeployments    int       `json:"max_deployments"`
	ActiveDeployments int       `json:"active_deployments"`
	MaxInstances      int       `json:"max_instances"`
	ActiveInstances   int       `json:"active_instances"`
	UpdatedAt         time.Time `json:"updated_at"`
}

// UpdateQuotaInput updates workspace compute quota ceilings.
type UpdateQuotaInput struct {
	MaxEngineUnits int
	MaxDeployments int
	MaxInstances   int
}

// DeploymentView enriches an ApplicationDeployment with environment & profile info.
type DeploymentView struct {
	*store.ApplicationDeployment
	EnvironmentName string                `json:"environment_name"`
	EnvironmentKind store.EnvironmentKind `json:"environment_kind"`
	EngineProfile   engine.Profile        `json:"engine_profile"`
}

// DeployInput binds an application to an environment and engine size.
type DeployInput struct {
	EnvironmentID string
	EngineSize    string
	ReleaseID     string
}

// ensureDefaultEnvironments seeds dev / debug / prod environments for a
// workspace the first time environments are queried, if none exist yet.
func (s *Service) ensureDefaultEnvironments(ctx context.Context, workspaceID string) error {
	existing, err := s.store.ListEnvironments(ctx, workspaceID)
	if err != nil {
		return err
	}
	if len(existing) > 0 {
		return nil
	}
	now := s.now().UTC()
	defaults := []*store.Environment{
		{
			ID:                 newID("env_"),
			WorkspaceID:        workspaceID,
			Name:               "dev",
			Kind:               store.EnvironmentKindDev,
			Description:        "Default notebook & interactive development environment.",
			EnvVars:            map[string]string{},
			ConnectionBindings: map[string]string{},
			Policies:           []string{},
			AllowedEngineSizes: []string{"xs", "s", "m"},
			DefaultEngineSize:  "s",
			CreatedAt:          now,
			UpdatedAt:          now,
		},
		{
			ID:                 newID("env_"),
			WorkspaceID:        workspaceID,
			Name:               "debug",
			Kind:               store.EnvironmentKindDebug,
			Description:        "Isolated application debug environment with bounded compute sizes.",
			EnvVars:            map[string]string{},
			ConnectionBindings: map[string]string{},
			Policies:           []string{},
			AllowedEngineSizes: []string{"xs", "s"},
			DefaultEngineSize:  "s",
			CreatedAt:          now.Add(time.Millisecond),
			UpdatedAt:          now.Add(time.Millisecond),
		},
		{
			ID:                 newID("env_"),
			WorkspaceID:        workspaceID,
			Name:               "prod",
			Kind:               store.EnvironmentKindDeploy,
			Description:        "Production deployment environment for published applications.",
			EnvVars:            map[string]string{},
			ConnectionBindings: map[string]string{},
			Policies:           []string{},
			AllowedEngineSizes: []string{"s", "m", "l", "xl"},
			DefaultEngineSize:  "m",
			CreatedAt:          now.Add(2 * time.Millisecond),
			UpdatedAt:          now.Add(2 * time.Millisecond),
		},
	}
	for _, env := range defaults {
		if err := s.store.CreateEnvironment(ctx, env); err != nil && !errors.Is(err, store.ErrConflict) {
			return err
		}
	}
	return nil
}

// ListEnvironments lists all environments in a workspace (seeding defaults on first call).
func (s *Service) ListEnvironments(ctx context.Context, a service.Actor, workspaceID string) ([]*store.Environment, error) {
	if err := s.access.Workspace(ctx, a, workspaceID, access.View); err != nil {
		return nil, err
	}
	if err := s.ensureDefaultEnvironments(ctx, workspaceID); err != nil {
		return nil, service.Internal(err)
	}
	envs, err := s.store.ListEnvironments(ctx, workspaceID)
	if err != nil {
		return nil, service.Internal(err)
	}
	return envs, nil
}

// CreateEnvironment creates a new environment in a workspace.
func (s *Service) CreateEnvironment(ctx context.Context, a service.Actor, in CreateEnvironmentInput) (*store.Environment, error) {
	if err := s.access.Authorize(ctx, a, authz.Resource{Type: authz.ResourceWorkspace, ID: in.WorkspaceID}, authz.PermManageEnvironments, service.NotFound("workspace not found")); err != nil {
		return nil, err
	}
	name := strings.ToLower(strings.TrimSpace(in.Name))
	if !envNameRe.MatchString(name) {
		return nil, service.BadRequest("environment name must match [a-z0-9][a-z0-9_-]{0,47}")
	}
	kind := in.Kind
	if kind == "" {
		kind = store.EnvironmentKindDeploy
	}
	if kind != store.EnvironmentKindDev && kind != store.EnvironmentKindDebug && kind != store.EnvironmentKindDeploy {
		return nil, service.BadRequest("kind must be dev, debug, or deploy")
	}
	sizes, defSize, err := validateEngineSizes(in.AllowedEngineSizes, in.DefaultEngineSize)
	if err != nil {
		return nil, err
	}
	now := s.now().UTC()
	env := &store.Environment{
		ID:                 newID("env_"),
		WorkspaceID:        in.WorkspaceID,
		Name:               name,
		Kind:               kind,
		Description:        strings.TrimSpace(in.Description),
		EnvVars:            cloneMap(in.EnvVars),
		ConnectionBindings: cloneMap(in.ConnectionBindings),
		Policies:           cloneSlice(in.Policies),
		AllowedEngineSizes: sizes,
		DefaultEngineSize:  defSize,
		CreatedAt:          now,
		UpdatedAt:          now,
	}
	if err := s.store.CreateEnvironment(ctx, env); err != nil {
		if errors.Is(err, store.ErrConflict) {
			return nil, service.Conflict("environment " + name + " already exists")
		}
		return nil, service.Internal(err)
	}
	return env, nil
}

// UpdateEnvironment modifies an existing workspace environment.
func (s *Service) UpdateEnvironment(ctx context.Context, a service.Actor, id string, in UpdateEnvironmentInput) (*store.Environment, error) {
	env, err := s.store.GetEnvironment(ctx, id)
	if err != nil {
		if errors.Is(err, store.ErrNotFound) {
			return nil, service.NotFound("environment not found")
		}
		return nil, service.Internal(err)
	}
	if err := s.access.Authorize(ctx, a, authz.Resource{Type: authz.ResourceEnvironment, ID: env.ID}, authz.PermConfigure, service.NotFound("environment not found")); err != nil {
		return nil, err
	}
	if in.Name != nil {
		name := strings.ToLower(strings.TrimSpace(*in.Name))
		if !envNameRe.MatchString(name) {
			return nil, service.BadRequest("environment name must match [a-z0-9][a-z0-9_-]{0,47}")
		}
		env.Name = name
	}
	if in.Kind != nil {
		kind := *in.Kind
		if kind != store.EnvironmentKindDev && kind != store.EnvironmentKindDebug && kind != store.EnvironmentKindDeploy {
			return nil, service.BadRequest("kind must be dev, debug, or deploy")
		}
		env.Kind = kind
	}
	if in.Description != nil {
		env.Description = strings.TrimSpace(*in.Description)
	}
	if in.EnvVars != nil {
		env.EnvVars = cloneMap(in.EnvVars)
	}
	if in.ConnectionBindings != nil {
		env.ConnectionBindings = cloneMap(in.ConnectionBindings)
	}
	if in.Policies != nil {
		env.Policies = cloneSlice(in.Policies)
	}
	if in.AllowedEngineSizes != nil || in.DefaultEngineSize != nil {
		sizesIn := env.AllowedEngineSizes
		if in.AllowedEngineSizes != nil {
			sizesIn = in.AllowedEngineSizes
		}
		defIn := env.DefaultEngineSize
		if in.DefaultEngineSize != nil {
			defIn = *in.DefaultEngineSize
		}
		sizes, defSize, err := validateEngineSizes(sizesIn, defIn)
		if err != nil {
			return nil, err
		}
		env.AllowedEngineSizes = sizes
		env.DefaultEngineSize = defSize
	}
	env.UpdatedAt = s.now().UTC()
	if err := s.store.UpdateEnvironment(ctx, env); err != nil {
		if errors.Is(err, store.ErrConflict) {
			return nil, service.Conflict("environment " + env.Name + " already exists")
		}
		return nil, service.Internal(err)
	}
	return env, nil
}

// DeleteEnvironment deletes an environment if no active deployments reference it.
func (s *Service) DeleteEnvironment(ctx context.Context, a service.Actor, id string) error {
	env, err := s.store.GetEnvironment(ctx, id)
	if err != nil {
		if errors.Is(err, store.ErrNotFound) {
			return service.NotFound("environment not found")
		}
		return service.Internal(err)
	}
	if err := s.access.Authorize(ctx, a, authz.Resource{Type: authz.ResourceWorkspace, ID: env.WorkspaceID}, authz.PermManageEnvironments, service.NotFound("environment not found")); err != nil {
		return err
	}
	deps, err := s.store.ListWorkspaceDeployments(ctx, env.WorkspaceID)
	if err != nil {
		return service.Internal(err)
	}
	for _, d := range deps {
		if d.EnvironmentID == env.ID && d.Status == "active" {
			return service.Conflict("environment " + env.Name + " still has active application deployments")
		}
	}
	if err := s.store.DeleteEnvironment(ctx, id); err != nil {
		if errors.Is(err, store.ErrNotFound) {
			return service.NotFound("environment not found")
		}
		return service.Internal(err)
	}
	return nil
}

// GetQuota returns the workspace's compute quota ceilings and live utilization.
func (s *Service) GetQuota(ctx context.Context, a service.Actor, workspaceID string) (*QuotaStatus, error) {
	if err := s.access.Workspace(ctx, a, workspaceID, access.View); err != nil {
		return nil, err
	}
	return s.computeQuotaStatus(ctx, workspaceID)
}

// UpdateQuota updates a workspace's compute quota ceilings
// (requires workspace:manage_compute_quota — owner or compute_admin).
func (s *Service) UpdateQuota(ctx context.Context, a service.Actor, workspaceID string, in UpdateQuotaInput) (*QuotaStatus, error) {
	if err := s.access.Authorize(ctx, a, authz.Resource{Type: authz.ResourceWorkspace, ID: workspaceID}, authz.PermManageComputeQuota, service.NotFound("workspace not found")); err != nil {
		return nil, err
	}
	if in.MaxEngineUnits < 1 || in.MaxEngineUnits > 10000 {
		return nil, service.BadRequest("max_engine_units must be between 1 and 10000")
	}
	if in.MaxDeployments < 1 || in.MaxDeployments > 1000 {
		return nil, service.BadRequest("max_deployments must be between 1 and 1000")
	}
	if in.MaxInstances < 1 || in.MaxInstances > 1000 {
		return nil, service.BadRequest("max_instances must be between 1 and 1000")
	}
	q := &store.WorkspaceQuota{
		WorkspaceID:    workspaceID,
		MaxEngineUnits: in.MaxEngineUnits,
		MaxDeployments: in.MaxDeployments,
		MaxInstances:   in.MaxInstances,
		UpdatedAt:      s.now().UTC(),
	}
	if err := s.store.UpsertWorkspaceQuota(ctx, q); err != nil {
		return nil, service.Internal(err)
	}
	return s.computeQuotaStatus(ctx, workspaceID)
}

func (s *Service) computeQuotaStatus(ctx context.Context, workspaceID string) (*QuotaStatus, error) {
	q, err := s.store.GetWorkspaceQuota(ctx, workspaceID)
	if err != nil {
		if !errors.Is(err, store.ErrNotFound) {
			return nil, service.Internal(err)
		}
		q = &store.WorkspaceQuota{
			WorkspaceID:    workspaceID,
			MaxEngineUnits: DefaultMaxEngineUnits,
			MaxDeployments: DefaultMaxDeployments,
			MaxInstances:   DefaultMaxInstances,
			UpdatedAt:      s.now().UTC(),
		}
	}
	deps, err := s.store.ListWorkspaceDeployments(ctx, workspaceID)
	if err != nil {
		return nil, service.Internal(err)
	}
	usedUnits := 0
	activeDeps := 0
	for _, d := range deps {
		if d.Status == "active" {
			usedUnits += d.EngineUnits
			activeDeps++
		}
	}
	insts, err := s.store.ListInstances(ctx, store.InstanceFilter{WorkspaceID: workspaceID})
	if err != nil {
		return nil, service.Internal(err)
	}
	activeInsts := 0
	for _, inst := range insts {
		if inst.Status == "running" {
			activeInsts++
		}
	}
	return &QuotaStatus{
		WorkspaceID:       workspaceID,
		MaxEngineUnits:    q.MaxEngineUnits,
		UsedEngineUnits:   usedUnits,
		MaxDeployments:    q.MaxDeployments,
		ActiveDeployments: activeDeps,
		MaxInstances:      q.MaxInstances,
		ActiveInstances:   activeInsts,
		UpdatedAt:         q.UpdatedAt,
	}, nil
}

// ListDeployments lists all deployments for an application.
func (s *Service) ListDeployments(ctx context.Context, a service.Actor, appID string) ([]DeploymentView, error) {
	app, err := s.access.Application(ctx, a, appID, access.View)
	if err != nil {
		return nil, err
	}
	if err := s.ensureDefaultEnvironments(ctx, app.WorkspaceID); err != nil {
		return nil, service.Internal(err)
	}
	deps, err := s.store.ListApplicationDeployments(ctx, app.ID)
	if err != nil {
		return nil, service.Internal(err)
	}
	envs, err := s.store.ListEnvironments(ctx, app.WorkspaceID)
	if err != nil {
		return nil, service.Internal(err)
	}
	envMap := make(map[string]*store.Environment, len(envs))
	for _, e := range envs {
		envMap[e.ID] = e
	}
	out := make([]DeploymentView, 0, len(deps))
	for _, d := range deps {
		v := DeploymentView{ApplicationDeployment: d}
		if e, ok := envMap[d.EnvironmentID]; ok {
			v.EnvironmentName = e.Name
			v.EnvironmentKind = e.Kind
		}
		if p, ok := engine.LookupProfile(d.EngineSize); ok {
			v.EngineProfile = p
		}
		out = append(out, v)
	}
	return out, nil
}

// Deploy creates or updates an ApplicationDeployment for (appID, environmentID)
// with the selected EngineSize, enforcing environment allowed_engine_sizes and
// workspace quota ceilings.
func (s *Service) Deploy(ctx context.Context, a service.Actor, appID string, in DeployInput) (*DeploymentView, error) {
	app, err := s.store.GetApplication(ctx, appID)
	if err != nil {
		if errors.Is(err, store.ErrNotFound) {
			return nil, service.NotFound("application not found")
		}
		return nil, service.Internal(err)
	}
	if err := s.access.Authorize(ctx, a, authz.Resource{Type: authz.ResourceApplication, ID: app.ID}, authz.PermDeploy, service.NotFound("application not found")); err != nil {
		return nil, err
	}
	env, err := s.store.GetEnvironment(ctx, strings.TrimSpace(in.EnvironmentID))
	if err != nil {
		if errors.Is(err, store.ErrNotFound) {
			return nil, service.BadRequest("environment not found")
		}
		return nil, service.Internal(err)
	}
	if env.WorkspaceID != app.WorkspaceID {
		return nil, service.BadRequest("environment belongs to a different workspace")
	}
	if err := s.access.Authorize(ctx, a, authz.Resource{Type: authz.ResourceEnvironment, ID: env.ID}, authz.PermDeploy, service.NotFound("environment not found")); err != nil {
		return nil, err
	}
	sizeID := strings.ToLower(strings.TrimSpace(in.EngineSize))
	if sizeID == "" {
		sizeID = env.DefaultEngineSize
	}
	prof, ok := engine.LookupProfile(sizeID)
	if !ok {
		return nil, service.BadRequest("unknown engine size %q", sizeID)
	}
	if !slices.Contains(env.AllowedEngineSizes, prof.ID) {
		return nil, service.BadRequest("engine size %q is not allowed in environment %q (allowed: %s)",
			prof.ID, env.Name, strings.Join(env.AllowedEngineSizes, ", "))
	}

	releaseID := strings.TrimSpace(in.ReleaseID)
	if releaseID == "" {
		if app.PublishedVersion > 0 {
			releaseID = fmt.Sprintf("v%d", app.PublishedVersion)
		} else {
			releaseID = fmt.Sprintf("draft-v%d", app.Version)
		}
	}

	var saved *store.ApplicationDeployment
	err = s.store.Tx(ctx, func(tx store.Store) error {
		if err := tx.LockWorkspace(ctx, app.WorkspaceID); err != nil {
			return err
		}
		quota, err := tx.GetWorkspaceQuota(ctx, app.WorkspaceID)
		if err != nil {
			if !errors.Is(err, store.ErrNotFound) {
				return err
			}
			quota = &store.WorkspaceQuota{
				WorkspaceID:    app.WorkspaceID,
				MaxEngineUnits: DefaultMaxEngineUnits,
				MaxDeployments: DefaultMaxDeployments,
				MaxInstances:   DefaultMaxInstances,
			}
		}
		allDeps, err := tx.ListWorkspaceDeployments(ctx, app.WorkspaceID)
		if err != nil {
			return err
		}
		existing, _ := tx.GetApplicationDeploymentByAppEnv(ctx, app.ID, env.ID)
		usedUnits := 0
		activeDeps := 0
		for _, d := range allDeps {
			if d.Status != "active" {
				continue
			}
			if existing != nil && d.ID == existing.ID {
				continue
			}
			usedUnits += d.EngineUnits
			activeDeps++
		}
		if usedUnits+prof.QuotaUnits > quota.MaxEngineUnits {
			return service.Errf(types.ErrCodeTooMany, "workspace engine quota exceeded (%d + %d > %d units)",
				usedUnits, prof.QuotaUnits, quota.MaxEngineUnits)
		}
		if activeDeps+1 > quota.MaxDeployments {
			return service.Errf(types.ErrCodeTooMany, "workspace deployment limit exceeded (%d / %d)",
				activeDeps, quota.MaxDeployments)
		}

		now := s.now().UTC()
		dep := &store.ApplicationDeployment{
			ID:            newID("dep_"),
			WorkspaceID:   app.WorkspaceID,
			ApplicationID: app.ID,
			EnvironmentID: env.ID,
			ReleaseID:     releaseID,
			EngineSize:    prof.ID,
			EngineUnits:   prof.QuotaUnits,
			Status:        "active",
			DeployedBy:    a.UserID,
			CreatedAt:     now,
			UpdatedAt:     now,
		}
		if existing != nil {
			dep.ID = existing.ID
			dep.CreatedAt = existing.CreatedAt
		}
		if err := tx.UpsertApplicationDeployment(ctx, dep); err != nil {
			return err
		}
		saved = dep
		return nil
	})
	if err != nil {
		return nil, err
	}
	return &DeploymentView{
		ApplicationDeployment: saved,
		EnvironmentName:       env.Name,
		EnvironmentKind:       env.Kind,
		EngineProfile:         prof,
	}, nil
}

// DeleteDeployment removes a deployment and releases its engine quota units.
func (s *Service) DeleteDeployment(ctx context.Context, a service.Actor, appID, deploymentID string) error {
	app, err := s.access.Application(ctx, a, appID, access.Configure)
	if err != nil {
		return err
	}
	dep, err := s.store.GetApplicationDeployment(ctx, deploymentID)
	if err != nil {
		if errors.Is(err, store.ErrNotFound) {
			return service.NotFound("deployment not found")
		}
		return service.Internal(err)
	}
	if dep.ApplicationID != app.ID {
		return service.NotFound("deployment not found")
	}
	if err := s.store.DeleteApplicationDeployment(ctx, dep.ID); err != nil {
		if errors.Is(err, store.ErrNotFound) {
			return service.NotFound("deployment not found")
		}
		return service.Internal(err)
	}
	return nil
}

func validateEngineSizes(allowed []string, def string) ([]string, string, error) {
	if len(allowed) == 0 {
		allowed = []string{"xs", "s", "m"}
	}
	seen := map[string]bool{}
	out := make([]string, 0, len(allowed))
	for _, raw := range allowed {
		prof, ok := engine.LookupProfile(raw)
		if !ok {
			return nil, "", service.BadRequest("unknown engine size %q", raw)
		}
		if !seen[prof.ID] {
			seen[prof.ID] = true
			out = append(out, prof.ID)
		}
	}
	def = strings.ToLower(strings.TrimSpace(def))
	if def == "" {
		def = out[0]
	}
	if !seen[def] {
		return nil, "", service.BadRequest("default engine size %q must be in allowed_engine_sizes", def)
	}
	return out, def, nil
}

func cloneMap(in map[string]string) map[string]string {
	out := make(map[string]string, len(in))
	for k, v := range in {
		k = strings.TrimSpace(k)
		if k != "" {
			out[k] = v
		}
	}
	return out
}

func cloneSlice(in []string) []string {
	out := make([]string, 0, len(in))
	for _, v := range in {
		v = strings.TrimSpace(v)
		if v != "" {
			out = append(out, v)
		}
	}
	return out
}

func newID(prefix string) string {
	var b [8]byte
	_, _ = rand.Read(b[:])
	return prefix + hex.EncodeToString(b[:])
}
