package application

import (
	"context"
	"encoding/json"
	"strings"
	"time"

	"calcside/cmd/calcside/internal/service"
	"calcside/cmd/calcside/internal/service/access"
	"calcside/internal/runtime"
	"calcside/internal/store"
	"calcside/internal/types"
)

// TestCaseInput carries the fields for creating or updating one test case.
type TestCaseInput struct {
	Name        string
	Description string
	Code        string
}

// ListTestCases returns an application's saved test cases and (when the draft
// resolves cleanly) the latest full-suite run for its current candidate.
func (s *Service) ListTestCases(ctx context.Context, a service.Actor, appID string) ([]*store.ApplicationTestCase, *store.ApplicationTestSuiteRun, error) {
	app, err := s.o.Access.Application(ctx, a, appID, access.View)
	if err != nil {
		return nil, nil, err
	}
	cases, err := s.o.Store.ListApplicationTestCases(ctx, app.WorkspaceID, app.ID)
	if err != nil {
		return nil, nil, fail(err)
	}
	if cases == nil {
		cases = []*store.ApplicationTestCase{}
	}
	var latestRun *store.ApplicationTestSuiteRun
	if len(cases) > 0 {
		a.WorkspaceID = app.WorkspaceID
		if rel, rerr := s.reviewRelease(ctx, a, app, s.o.Sandbox, s.o.Now()); rerr == nil && rel != nil {
			if tr, terr := s.o.Store.GetApplicationTestSuiteRun(ctx, app.WorkspaceID, app.ID, rel.ID); terr == nil {
				latestRun = tr
			}
		}
	}
	return cases, latestRun, nil
}

// CreateTestCase saves a new test case on an application.
func (s *Service) CreateTestCase(ctx context.Context, a service.Actor, appID string, req TestCaseInput) (*store.ApplicationTestCase, error) {
	app, err := s.o.Access.Application(ctx, a, appID, access.Configure)
	if err != nil {
		return nil, err
	}
	now := s.o.Now().UTC()
	tc := &store.ApplicationTestCase{
		ApplicationID: app.ID,
		WorkspaceID:   app.WorkspaceID,
		Name:          strings.TrimSpace(req.Name),
		Description:   strings.TrimSpace(req.Description),
		Code:          req.Code,
		CreatedAt:     now,
		UpdatedAt:     now,
	}
	if err := store.ValidateApplicationTestCase(tc); err != nil {
		return nil, service.BadRequest("%s", err.Error())
	}
	if err := s.o.Store.CreateApplicationTestCase(ctx, tc); err != nil {
		return nil, fail(err)
	}
	return tc, nil
}

// UpdateTestCase updates an existing test case on an application.
func (s *Service) UpdateTestCase(ctx context.Context, a service.Actor, appID, caseID string, req TestCaseInput) (*store.ApplicationTestCase, error) {
	app, err := s.o.Access.Application(ctx, a, appID, access.Configure)
	if err != nil {
		return nil, err
	}
	existing, err := s.o.Store.GetApplicationTestCase(ctx, app.WorkspaceID, app.ID, caseID)
	if err != nil {
		return nil, fail(err)
	}
	tc := &store.ApplicationTestCase{
		ID:            existing.ID,
		ApplicationID: app.ID,
		WorkspaceID:   app.WorkspaceID,
		Name:          strings.TrimSpace(req.Name),
		Description:   strings.TrimSpace(req.Description),
		Code:          req.Code,
		CreatedAt:     existing.CreatedAt,
		UpdatedAt:     s.o.Now().UTC(),
	}
	if err := store.ValidateApplicationTestCase(tc); err != nil {
		return nil, service.BadRequest("%s", err.Error())
	}
	ok, err := s.o.Store.UpdateApplicationTestCase(ctx, tc)
	if err != nil {
		return nil, fail(err)
	}
	if !ok {
		return nil, service.NotFound("test case not found")
	}
	return tc, nil
}

// DeleteTestCase removes a test case from an application.
func (s *Service) DeleteTestCase(ctx context.Context, a service.Actor, appID, caseID string) error {
	app, err := s.o.Access.Application(ctx, a, appID, access.Configure)
	if err != nil {
		return err
	}
	ok, err := s.o.Store.DeleteApplicationTestCase(ctx, app.WorkspaceID, app.ID, caseID)
	if err != nil {
		return fail(err)
	}
	if !ok {
		return service.NotFound("test case not found")
	}
	return nil
}

func (s *Service) testRelease(ctx context.Context, a service.Actor, app *store.Application) (*store.ServingRelease, error) {
	a.WorkspaceID = app.WorkspaceID
	b, err := s.o.Sandbox.BuildTestBoundary(ctx, a, app.Spec)
	if err != nil {
		return nil, fail(err)
	}
	rel, err := newRelease(app, b, s.o.Now())
	if err != nil {
		return nil, fail(err)
	}
	return rel, nil
}

// RunTestCases executes all saved test cases (or a filtered subset when
// caseIDs is non-empty) against the exact draft candidate in fresh sessions.
// Full-suite runs are persisted against (application_id, candidate) to gate
// reviewed publish.
func (s *Service) RunTestCases(ctx context.Context, a service.Actor, appID string, version int64, caseIDs []string) (*store.ApplicationTestSuiteRun, error) {
	app, err := s.o.Access.Application(ctx, a, appID, access.Configure)
	if err != nil {
		return nil, err
	}
	if version < 1 {
		return nil, service.BadRequest("version required")
	}
	if app.Version != version {
		return nil, service.Conflict("application changed")
	}
	allCases, err := s.o.Store.ListApplicationTestCases(ctx, app.WorkspaceID, app.ID)
	if err != nil {
		return nil, fail(err)
	}

	var targets []*store.ApplicationTestCase
	fullSuite := len(caseIDs) == 0
	if fullSuite {
		targets = allCases
	} else {
		wanted := make(map[string]bool, len(caseIDs))
		for _, id := range caseIDs {
			wanted[id] = true
		}
		for _, tc := range allCases {
			if wanted[tc.ID] {
				targets = append(targets, tc)
			}
		}
		if len(targets) == 0 {
			return nil, service.NotFound("test case not found")
		}
	}

	select {
	case s.testSlots <- struct{}{}:
		defer func() { <-s.testSlots }()
	default:
		return nil, service.Errf(types.ErrCodeTooMany, "too many tests running")
	}

	runCtx, cancel := context.WithTimeout(ctx, 60*time.Second)
	defer cancel()

	a.WorkspaceID = app.WorkspaceID
	rel, err := s.testRelease(runCtx, a, app)
	if err != nil {
		return nil, err
	}
	owner, err := s.owner(runCtx, app.UserID)
	if err != nil {
		return nil, err
	}

	now := s.o.Now().UTC()
	started := time.Now()
	suite := &store.ApplicationTestSuiteRun{
		ApplicationID: app.ID,
		WorkspaceID:   app.WorkspaceID,
		Candidate:     rel.ID,
		Status:        "passed",
		Total:         len(targets),
		Results:       make([]store.ApplicationTestCaseResult, 0, len(targets)),
		RunBy:         a.UserID,
		RunAt:         now,
	}

	if len(targets) == 0 {
		return suite, nil
	}

	// Prepare one ephemeral replica for the candidate without real workspace
	// secrets; each runtime.Invoke enters an isolated call scope so cases do
	// not share mutable state.
	replicaID := store.NewID("apv_")
	prep, cleanup, err := s.prepare(runCtx, app.WorkspaceID, &runtime.PrepareRequest{
		CreateRequest: runtime.CreateRequest{
			InstanceID: replicaID, Owner: owner,
			Labels: map[string]string{"name": app.Name, "application_id": app.ID},
			Spec:   rel.Spec, Policies: rel.Policies, Modules: rel.Modules,
			ExpiresAt: now.Add(60 * time.Second), Epoch: 1,
		},
		ReleaseID: rel.ID, Generation: 1, Program: rel.Program,
		PrepareID: store.NewID("prep_"),
		TestOnly:  true,
	})
	if cleanup != nil {
		defer cleanup()
	}
	if err != nil {
		return nil, err
	}

	if prep.Result.Error != nil {
		// Program failed to prepare: every test case fails with the init error.
		suite.Status = "failed"
		suite.Failed = len(targets)
		for _, tc := range targets {
			suite.Results = append(suite.Results, store.ApplicationTestCaseResult{
				CaseID:       tc.ID,
				CaseName:     tc.Name,
				Status:       "failed",
				DurationMs:   prep.Result.DurationMs,
				Steps:        int64(prep.Result.Steps),
				Stdout:       prep.Result.Stdout,
				ErrorCode:    string(prep.Result.Error.Code),
				ErrorMessage: "init failed: " + prep.Result.Error.Message,
			})
		}
		suite.DurationMs = time.Since(started).Milliseconds()
		if fullSuite {
			if serr := s.o.Store.SaveApplicationTestSuiteRun(ctx, suite); serr != nil {
				return nil, fail(serr)
			}
		}
		return suite, nil
	}

	actor := runtime.Owner{UserID: a.UserID, Email: a.Email}
	for _, tc := range targets {
		res := s.executeTestCase(runCtx, app, rel, replicaID, owner, actor, prep.Epoch, tc)
		suite.Results = append(suite.Results, res)
		if res.Status == "passed" {
			suite.Passed++
		} else {
			suite.Failed++
			suite.Status = "failed"
		}
	}
	suite.DurationMs = time.Since(started).Milliseconds()

	if fullSuite {
		if serr := s.o.Store.SaveApplicationTestSuiteRun(ctx, suite); serr != nil {
			return nil, fail(serr)
		}
	}
	return suite, nil
}

func (s *Service) executeTestCase(
	ctx context.Context,
	app *store.Application,
	rel *store.ServingRelease,
	replicaID string,
	owner, actor runtime.Owner,
	epoch int64,
	tc *store.ApplicationTestCase,
) store.ApplicationTestCaseResult {
	res := store.ApplicationTestCaseResult{
		CaseID:   tc.ID,
		CaseName: tc.Name,
		Status:   "passed",
	}

	out, err := s.o.Runtime.Invoke(ctx, &runtime.InvokeRequest{
		InstanceID: replicaID, Owner: owner, Actor: actor,
		ReleaseID: rel.ID, Generation: 1, Epoch: epoch,
		InvokeID: store.NewID("inv_"), Input: json.RawMessage(`{}`),
		TestCode: tc.Code,
	})
	if out != nil {
		s.o.Audit.RecordWorkspace(app.WorkspaceID, out.Audit)
		res.DurationMs = out.Result.DurationMs
		res.Steps = int64(out.Result.Steps)
		res.Stdout = out.Result.Stdout
	}
	if err != nil || out == nil {
		res.Status = "failed"
		if err != nil {
			res.ErrorMessage = err.Error()
		} else {
			res.ErrorMessage = "runtime invoke failed"
		}
		return res
	}
	if out.Result.Error != nil {
		res.Status = "failed"
		res.ErrorCode = out.Result.Error.Code
		res.ErrorMessage = out.Result.Error.Message
		return res
	}
	return res
}
