// Package application manages durable named-function drafts and their
// publish/test/invoke lifecycle (EP-0014). Authorization always runs
// before any mutation; secrets resolve in memory only.
package application

import (
	"context"
	"encoding/json"
	"errors"
	"strings"
	"sync"
	"time"

	"calcside/cmd/calcside/internal/guardrails"
	"calcside/cmd/calcside/internal/service"
	"calcside/cmd/calcside/internal/service/access"
	runsvc "calcside/cmd/calcside/internal/service/run"
	"calcside/cmd/calcside/internal/service/sandbox"
	"calcside/internal/runtime"
	"calcside/internal/store"
	"calcside/internal/types"
)

const scaffold = "def main(input):\n    # Accept a JSON object and return a JSON object.\n    output = {\"message\": \"Hello, \" + str(input.get(\"name\", \"world\"))}\n    return output\n"

type Options struct {
	Store   store.Store
	Runtime runtime.Runtime
	Access  *access.Checker
	Sandbox *sandbox.Service
	Audit   AuditSink
	// Runs, when set, records durable runs and dispatches handlers
	// (EP-0016). Nil keeps tests ephemeral.
	Runs                             *runsvc.Service
	MaxPerUser                       int
	MaxReleasesPerApp                int
	MaxConcurrentInvokesPerWorkspace int
	MaxConcurrentTestsPerWorkspace   int
	Now                              func() time.Time
}

type Service struct {
	o Options
	// testSlots bounds global concurrent ephemeral Test admissions.
	testSlots chan struct{}
	// per-workspace concurrency caps prevent noisy-neighbor starvation.
	invokeLimiter *guardrails.ConcurrencyLimiter
	testLimiter   *guardrails.ConcurrencyLimiter
	// rr round-robins invoke selection across each pin's ready replica
	// pool — keyed by pin id so interleaved apps never alias workers.
	// Process-local only; bindings/leases stay the shared authority.
	rr sync.Map
}

func New(o Options) (*Service, error) {
	if o.Store == nil || o.Access == nil || o.Sandbox == nil || o.Runtime == nil {
		return nil, errors.New("application: missing dependency")
	}
	if o.Now == nil {
		o.Now = time.Now
	}
	if o.Audit == nil {
		o.Audit = nopAudit{}
	}
	if o.MaxReleasesPerApp == 0 {
		o.MaxReleasesPerApp = store.DefaultMaxReleasesPerApplication
	}
	invLimit := o.MaxConcurrentInvokesPerWorkspace
	if invLimit == 0 {
		invLimit = 16
	}
	testLimit := o.MaxConcurrentTestsPerWorkspace
	if testLimit == 0 {
		testLimit = 4
	}
	return &Service{
		o:             o,
		testSlots:     make(chan struct{}, 8),
		invokeLimiter: guardrails.NewConcurrencyLimiter(invLimit),
		testLimiter:   guardrails.NewConcurrencyLimiter(testLimit),
	}, nil
}

// SetMaxReleasesPerApp overrides the release-count limit per application.
func (s *Service) SetMaxReleasesPerApp(n int) { s.o.MaxReleasesPerApp = n }

// SetInvokeConcurrencyLimit overrides the per-workspace concurrent invoke cap.
func (s *Service) SetInvokeConcurrencyLimit(n int) {
	s.invokeLimiter = guardrails.NewConcurrencyLimiter(n)
}

// AuditSink persists replica audit batches. Replica ids (apv_…) are
// not instance rows, so the workspace arrives with the call — there is
// no instance to look up.
type AuditSink interface {
	RecordWorkspace(workspaceID string, b runtime.AuditBatch)
}

type nopAudit struct{}

func (nopAudit) RecordWorkspace(string, runtime.AuditBatch) {}

type View struct {
	Application           *store.Application `json:"application"`
	Status                string             `json:"status"`
	ReleaseID             string             `json:"release_id,omitempty"`
	ErrorCode             string             `json:"error_code,omitempty"`
	HasUnpublishedChanges bool               `json:"has_unpublished_changes"`
}

type RunView struct {
	Result     runtime.ProgramResult `json:"result"`
	OutputJSON string                `json:"output_json,omitempty"`
	RunID      string                `json:"run_id,omitempty"`
	RunStatus  string                `json:"run_status,omitempty"`
	Waiting    *runsvc.WaitingRef    `json:"waiting,omitempty"`
}

type CreateRequest struct {
	Name         string
	Sections     []store.ApplicationSection
	Spec         json.RawMessage
	InputSchema  json.RawMessage
	OutputSchema json.RawMessage
}

type UpdateRequest struct {
	Version      int64
	Name         string
	Sections     []store.ApplicationSection
	Spec         json.RawMessage
	InputSchema  json.RawMessage
	OutputSchema json.RawMessage
}

func specOr(raw json.RawMessage) json.RawMessage {
	if len(raw) == 0 {
		return json.RawMessage(`{}`)
	}
	return raw
}

// boundary normalizes + validates the spec through the sandbox so
// drafts store refs-only normalized settings (policies preserved).
func (s *Service) boundary(ctx context.Context, a service.Actor, appWS string, raw json.RawMessage) (json.RawMessage, runtime.PolicyBundle, []runtime.Secret, error) {
	a.WorkspaceID = appWS
	spec, policies, secrets, err := s.o.Sandbox.ApplicationBoundary(ctx, a, raw)
	if err != nil {
		return nil, runtime.PolicyBundle{}, nil, fail(err)
	}
	return spec, policies, secrets, nil
}

// draftBoundary is the descriptor-mode twin of boundary for draft
// writes: identical normalization and policy snapshot but the vault is
// described, never decrypted — saving a draft must never open
// ciphertext. Publish/test still resolve through boundary.
func (s *Service) draftBoundary(ctx context.Context, a service.Actor, appWS string, raw json.RawMessage) (json.RawMessage, runtime.PolicyBundle, []runtime.Secret, error) {
	a.WorkspaceID = appWS
	spec, policies, secrets, err := s.o.Sandbox.ApplicationReviewBoundary(ctx, a, raw)
	if err != nil {
		return nil, runtime.PolicyBundle{}, nil, fail(err)
	}
	return spec, policies, secrets, nil
}

func (s *Service) Create(ctx context.Context, a service.Actor, r CreateRequest) (*View, error) {
	if err := s.o.Access.ApplicationCreate(ctx, a, a.WorkspaceID); err != nil {
		return nil, err
	}
	name := strings.TrimSpace(r.Name)
	if name == "" {
		name = "Untitled application"
	}
	// Normalize + validate the spec before persistence: refs only,
	// capabilities pass through the same boundary as instances;
	// extension refs arrive already pinned by SpecPinner.
	spec, _, _, err := s.draftBoundary(ctx, a, a.WorkspaceID, specOr(r.Spec))
	if err != nil {
		return nil, fail(err)
	}
	spec = applicationDraftSpec(specOr(r.Spec), spec)
	sections := r.Sections
	if len(sections) == 0 {
		sections = []store.ApplicationSection{{ID: "main", Code: scaffold}}
	}
	app, err := store.NewApplication(a.WorkspaceID, a.UserID, name, sections, spec, r.InputSchema, r.OutputSchema, s.o.Now())
	if err != nil {
		return nil, fail(err)
	}
	// Global per-user quota + create are atomic across all workspaces under the
	// user row lock so concurrent creates cannot exceed the remaining quota.
	if err := s.o.Store.CreateApplicationWithQuota(ctx, app, s.o.MaxPerUser); err != nil {
		if errors.Is(err, store.ErrQuotaExceeded) {
			return nil, service.Errf(types.ErrCodeTooMany, "application limit reached")
		}
		return nil, fail(err)
	}
	return s.view(ctx, app), nil
}

func (s *Service) Update(ctx context.Context, a service.Actor, id string, r UpdateRequest) (*View, error) {
	app, err := s.o.Access.Application(ctx, a, id, access.Configure)
	if err != nil {
		return nil, err
	}
	if r.Version < 1 {
		return nil, service.BadRequest("version required")
	}
	name := strings.TrimSpace(r.Name)
	if name == "" {
		name = app.Name
	}
	spec := r.Spec
	if len(spec) == 0 {
		spec = app.Spec
	}
	norm, _, _, err := s.draftBoundary(ctx, a, app.WorkspaceID, spec)
	if err != nil {
		return nil, fail(err)
	}
	norm = applicationDraftSpec(spec, norm)
	next := &store.Application{
		ID: app.ID, WorkspaceID: app.WorkspaceID, UserID: app.UserID,
		Name: name, Sections: r.Sections, Spec: norm,
		InputSchema: r.InputSchema, OutputSchema: r.OutputSchema,
		UpdatedAt: s.o.Now().UTC(),
	}
	if err := store.ValidateApplication(next); err != nil {
		return nil, service.BadRequest("invalid application")
	}
	ok, err := s.o.Store.UpdateApplicationDraft(ctx, next, r.Version)
	if err != nil {
		return nil, fail(err)
	}
	if !ok {
		return nil, service.Errf(types.ErrCodeConflict, "application changed")
	}
	cur, err := s.o.Store.GetApplication(ctx, next.WorkspaceID, id)
	if err != nil {
		return nil, fail(err)
	}
	return s.view(ctx, cur), nil
}

func (s *Service) Get(ctx context.Context, a service.Actor, id string) (*View, error) {
	app, err := s.o.Access.Application(ctx, a, id, access.View)
	if err != nil {
		return nil, err
	}
	return s.view(ctx, app), nil
}

func (s *Service) List(ctx context.Context, a service.Actor, after string, limit int) ([]*View, error) {
	filter, err := s.o.Access.Applications(ctx, a)
	if err != nil {
		return nil, err
	}
	filter.AfterID = after
	if limit < 0 || limit > 200 {
		return nil, service.BadRequest("limit must be between 1 and 200")
	}
	filter.Limit = limit
	rows, err := s.o.Store.ListApplications(ctx, filter)
	if err != nil {
		return nil, fail(err)
	}
	out := make([]*View, 0, len(rows))
	for _, r := range rows {
		out = append(out, s.view(ctx, r))
	}
	return out, nil
}

func (s *Service) Delete(ctx context.Context, a service.Actor, id string, version int64) error {
	app, err := s.o.Access.ApplicationRelease(ctx, a, id)
	if err != nil {
		return err
	}
	ok, err := s.o.Store.DeleteApplication(ctx, app.WorkspaceID, id, version, s.o.Now())
	if err != nil {
		return fail(err)
	}
	if !ok {
		return service.Errf(types.ErrCodeConflict, "application changed")
	}
	// Keys bound to this application die with it.
	if err := s.o.Store.RevokeBoundKeys(ctx, id); err != nil {
		return fail(err)
	}
	// Still-open runs are cancelled with the app.
	if s.o.Runs != nil {
		for _, st := range []string{store.RunWaiting, store.RunUnknown} {
			runs, err := s.o.Store.ListRuns(ctx, store.RunFilter{
				WorkspaceID: app.WorkspaceID, ApplicationID: app.ID, Status: st, Limit: 200})
			if err != nil {
				return fail(err)
			}
			for _, r := range runs {
				_, _ = s.o.Store.CancelRun(ctx, r.ID, s.o.Now().UTC())
			}
		}
	}
	if app.PersistentInstanceID != "" {
		s.rr.Delete(app.PersistentInstanceID)
	}
	return nil
}

func fail(err error) error {
	var domain *service.Error
	if errors.As(err, &domain) {
		switch domain.Code {
		case types.ErrCodeBadRequest, types.ErrCodeBadSpec, types.ErrCodeBadCapability,
			types.ErrCodeBadPolicy, types.ErrCodeBadSecret, types.ErrCodeTooLarge:
			return service.Errf(domain.Code, "invalid application settings")
		case types.ErrCodeForbidden:
			return service.Forbidden("application access denied")
		case types.ErrCodeNotFound:
			return service.NotFound("application not found")
		case types.ErrCodeTooMany:
			return service.Errf(types.ErrCodeTooMany, "application capacity exhausted")
		case types.ErrCodeConflict:
			return service.Conflict("application changed")
		case types.ErrCodeNotRunning:
			return service.Errf(types.ErrCodeNotRunning, "application is not ready")
		}
	}
	switch {
	case errors.Is(err, store.ErrApplicationDraftConflict):
		return service.Conflict("application draft changed")
	case errors.Is(err, store.ErrApplicationBaseConflict):
		return service.Conflict("published base changed")
	case errors.Is(err, store.ErrTestSuiteNotPassed):
		return service.BadRequest("all test cases must pass for this candidate before publishing")
	case errors.Is(err, store.ErrConflict):
		return service.Conflict("application changed")
	case err == nil:
		return nil
	case errors.Is(err, store.ErrNotFound):
		return service.NotFound("application not found")
	case errors.Is(err, store.ErrConflict):
		return service.Errf(types.ErrCodeConflict, "application changed")
	case errors.Is(err, store.ErrInvalidServingRecord):
		return service.BadRequest("invalid application")
	case errors.Is(err, runtime.ErrTooMany):
		return service.Errf(types.ErrCodeTooMany, "application capacity exhausted")
	case errors.Is(err, runtime.ErrBadSpec), errors.Is(err, runtime.ErrBadCapability):
		return service.BadRequest("invalid application runtime settings")
	case errors.Is(err, runtime.ErrStaleEpoch), errors.Is(err, runtime.ErrNotRunning), errors.Is(err, runtime.ErrNotFound):
		return service.Errf(types.ErrCodeNotRunning, "application is not ready")
	default:
		// Never leak source/spec/secret text — fixed message.
		return service.Internal(errors.New("application error"))
	}
}
