package application

import (
	"context"
	"encoding/json"
	"errors"
	"regexp"
	"time"

	"go.opentelemetry.io/otel/attribute"
	"go.opentelemetry.io/otel/codes"
	"go.opentelemetry.io/otel/trace"

	"calcside/cmd/calcside/internal/service"
	"calcside/cmd/calcside/internal/service/access"
	runsvc "calcside/cmd/calcside/internal/service/run"
	"calcside/cmd/calcside/internal/service/sandbox"
	"calcside/internal/runtime"
	"calcside/internal/store"
	"calcside/internal/telemetry"
	"calcside/internal/types"
)

// The caller defers cleanup before checking the outcome. In particular, a
// successful test must retain its replica until Invoke has finished.
func (s *Service) prepare(ctx context.Context, workspaceID string, req *runtime.PrepareRequest) (*runtime.PrepareResponse, func(), error) {
	resp, err := s.o.Runtime.Prepare(ctx, req)
	epoch := req.Epoch
	if resp != nil {
		s.o.Audit.RecordWorkspace(workspaceID, resp.Audit)
		epoch = resp.Epoch
	}
	cleanup := func() {
		cctx, cancel := context.WithTimeout(context.Background(), 3*time.Second)
		defer cancel()
		_, _ = s.o.Runtime.Delete(cctx, &runtime.DeleteRequest{
			InstanceID: req.InstanceID, Owner: req.Owner, Epoch: epoch})
	}
	if err != nil {
		return nil, cleanup, fail(err)
	}
	if resp == nil {
		return nil, cleanup, fail(errNilResult)
	}
	return resp, cleanup, nil
}

var errNilResult = errors.New("empty runtime response")

// finishRun maps a run outcome onto the wire view.
func runView(oc *runsvc.Outcome, res runtime.ProgramResult) *RunView {
	rv := &RunView{Result: res}
	if oc != nil {
		rv.RunID = oc.RunID
		rv.RunStatus = oc.Status
		rv.Waiting = oc.Waiting
		if oc.OutputRaw != nil {
			rv.OutputJSON = string(oc.OutputRaw)
		} else if res.Output != nil {
			// Cipher-less runs record without output; the caller
			// still gets the live result.
			rv.OutputJSON = string(res.Output)
		}
	} else if res.Output != nil {
		rv.OutputJSON = string(res.Output)
	}
	return rv
}

func (s *Service) completeRun(ctx context.Context, st *runsvc.Started, invokeID string, out *runtime.InvokeResponse, invokeErr error) (*runsvc.Outcome, error) {
	cctx, cancel := context.WithTimeout(context.WithoutCancel(ctx), 3*time.Second)
	defer cancel()
	if out == nil && invokeErr != nil {
		if ss, ok := runtime.InvokeStreamFromContext(ctx).(runtime.InvokeStreamSinkStats); ok {
			if started, items, bytes := ss.Stats(); started {
				out = &runtime.InvokeResponse{Result: runtime.ProgramResult{
					ID: invokeID, Streaming: true,
					StreamItems: items, StreamBytes: bytes,
				}}
			}
		}
	}
	return s.o.Runs.Complete(cctx, st, 0, 1, "main", "", out, invokeErr)
}

func (s *Service) owner(ctx context.Context, userID string) (runtime.Owner, error) {
	u, err := s.o.Store.GetUser(ctx, userID)
	if err != nil {
		return runtime.Owner{}, fail(err)
	}
	return runtime.Owner{UserID: u.ID, Email: u.Email}, nil
}

// release builds the immutable release from the app's draft —
// normalized boundary, default object schemas materialized here.
func (s *Service) release(ctx context.Context, a service.Actor, app *store.Application) (*store.ServingRelease, []runtime.Secret, error) {
	// Module and vault resolution are workspace-scoped: the app's own
	// workspace is authoritative, never the caller's selection.
	a.WorkspaceID = app.WorkspaceID
	b, err := s.o.Sandbox.BuildBoundary(ctx, a, app.Spec, true)
	if err != nil {
		return nil, nil, fail(err)
	}
	rel, err := newRelease(app, b, s.o.Now())
	if err != nil {
		return nil, nil, fail(err)
	}
	return rel, b.Secrets, nil
}

func newRelease(app *store.Application, b *sandbox.Boundary, at time.Time) (*store.ServingRelease, error) {
	in, out := app.InputSchema, app.OutputSchema
	if in == nil {
		in = store.DefaultApplicationSchema()
	}
	if out == nil {
		out = json.RawMessage(`{}`)
	}
	// Notebook release: every section compiles as an ordinary
	// section whose path is <id>.star.
	sources := make(map[string][]byte, len(app.Sections))
	for _, sec := range app.Sections {
		sources[sec.ID+".star"] = []byte(sec.Code)
	}
	return store.NewServingReleaseWithModules(app.WorkspaceID, app.UserID, b.Spec, b.Policies,
		runtime.ProgramBundle{
			Sources:      sources,
			InputSchema:  in,
			OutputSchema: out,
		}, b.Modules, at)
}

// Publish: access -> exact version -> build release -> prepare once ->
// audit -> reject failed prepare -> atomic store CAS. No DB write until
// the program proves it can initialize.
func (s *Service) Publish(ctx context.Context, a service.Actor, id string, version int64) (*View, error) {
	app, err := s.o.Access.ApplicationRelease(ctx, a, id)
	if err != nil {
		return nil, err
	}
	if version < 1 || app.Version != version {
		return nil, service.Conflict("application changed")
	}
	if app.PublishedVersion == version && app.PersistentInstanceID != "" {
		return s.view(ctx, app), nil
	}
	ctx, cancel := context.WithTimeout(ctx, 10*time.Second)
	defer cancel()
	rel, secs, err := s.release(ctx, a, app)
	if err != nil {
		return nil, err
	}
	owner, err := s.owner(ctx, app.UserID)
	if err != nil {
		return nil, err
	}
	replicaID := store.NewID("apv_")
	prep, cleanup, err := s.prepare(ctx, app.WorkspaceID, &runtime.PrepareRequest{
		CreateRequest: runtime.CreateRequest{
			InstanceID: replicaID, Owner: owner,
			Labels: map[string]string{"name": app.Name, "application_id": app.ID},
			Spec:   rel.Spec, Policies: rel.Policies, Modules: rel.Modules, Secrets: secs,
			ExpiresAt: s.o.Now().Add(30 * time.Second), Epoch: 1,
		},
		ReleaseID: rel.ID, Generation: 1, Program: rel.Program,
		PrepareID: store.NewID("prep_"),
	})
	defer cleanup()
	if err != nil {
		return nil, err
	}
	if prep.Result.Error != nil {
		return nil, service.BadRequest("program failed to prepare")
	}
	_, err = s.o.Store.PublishApplication(ctx, app.WorkspaceID, id, version, rel, s.o.Now())
	if err != nil {
		return nil, fail(err)
	}
	cur, err := s.o.Store.GetApplication(ctx, id)
	if err != nil {
		return nil, fail(err)
	}
	return s.view(ctx, cur), nil
}

// entryPattern is the public entry-name shape: a Starlark identifier.
var entryPattern = regexp.MustCompile(`^[A-Za-z][A-Za-z0-9_]{0,63}$`)

// Test runs a draft ephemerally — prepare + one invoke, nothing
// persisted. The semaphore bounds concurrent admissions; a failed
// prepare still returns the engine result so the UI shows the error.
// An entry other than "" / "main" is a debug run: the input is passed
// verbatim (no input schema, no handler-context object), the output
// skips schema validation, and no run is recorded — interrupt.* ops
// report that interrupts are only available in application runs.
func (s *Service) Test(ctx context.Context, a service.Actor, id string, version int64, input json.RawMessage, entry string) (*RunView, error) {
	if entry != "" && !entryPattern.MatchString(entry) {
		return nil, service.BadRequest("invalid entry name")
	}
	app, err := s.o.Access.Application(ctx, a, id, access.Configure)
	if err != nil {
		return nil, err
	}
	if app.Version != version {
		return nil, service.Errf(types.ErrCodeConflict, "application changed")
	}
	select {
	case s.testSlots <- struct{}{}:
		defer func() { <-s.testSlots }()
	default:
		return nil, service.Errf(types.ErrCodeTooMany, "too many tests running")
	}
	ctx, cancel := context.WithTimeout(ctx, 10*time.Second)
	defer cancel()
	rel, secs, err := s.release(ctx, a, app)
	if err != nil {
		return nil, err
	}
	owner, err := s.owner(ctx, app.UserID)
	if err != nil {
		return nil, err
	}
	replicaID := store.NewID("apv_")
	prep, cleanup, err := s.prepare(ctx, app.WorkspaceID, &runtime.PrepareRequest{
		CreateRequest: runtime.CreateRequest{
			InstanceID: replicaID, Owner: owner,
			Labels: map[string]string{"name": app.Name, "application_id": app.ID},
			Spec:   rel.Spec, Policies: rel.Policies, Modules: rel.Modules, Secrets: secs,
			ExpiresAt: s.o.Now().Add(30 * time.Second), Epoch: 1,
		},
		ReleaseID: rel.ID, Generation: 1, Program: rel.Program,
		PrepareID: store.NewID("prep_"),
	})
	defer cleanup()
	if err != nil {
		return nil, err
	}
	if prep.Result.Error != nil {
		return &RunView{Result: prep.Result}, nil
	}
	// Durable run: pin the release so later handler steps can load it,
	// then record + invoke + complete the first step. Debug entries
	// skip all run bookkeeping — the invoke carries no run identity.
	debug := entry != "" && entry != "main"
	var st *runsvc.Started
	if s.o.Runs != nil && !debug {
		if err := s.o.Store.CreateServingRelease(ctx, rel); err != nil &&
			!errors.Is(err, store.ErrConflict) {
			return nil, fail(err)
		}
		st, err = s.o.Runs.Begin(ctx, app, rel, store.RunTriggerTest, a)
		if err != nil {
			return nil, err
		}
	}
	var slots []runtime.InterruptSlot
	var runID string
	if st != nil {
		slots, runID = st.Interrupts, st.Run.ID
	}
	invokeID := store.NewID("inv_")
	out, err := s.o.Runtime.Invoke(ctx, &runtime.InvokeRequest{
		InstanceID: replicaID, Owner: owner,
		Actor:     runtime.Owner{UserID: a.UserID, Email: a.Email},
		ReleaseID: rel.ID, Generation: 1, Epoch: prep.Epoch,
		InvokeID: invokeID, Input: input,
		Entry: entry, Debug: debug,
		RunID: runID, Step: 0, Interrupts: slots,
	})
	if out != nil {
		s.o.Audit.RecordWorkspace(app.WorkspaceID, out.Audit)
	}
	if st != nil {
		oc, cerr := s.completeRun(ctx, st, invokeID, out, err)
		if cerr != nil {
			return nil, cerr
		}
		var res runtime.ProgramResult
		if out != nil {
			res = out.Result
		}
		return runView(oc, res), nil
	}
	if err != nil {
		return nil, fail(err)
	}
	if out == nil {
		return nil, fail(errNilResult)
	}
	return runView(nil, out.Result), nil
}

// Invoke runs the published application against its fenced live replica.
func (s *Service) Invoke(ctx context.Context, a service.Actor, id string, input json.RawMessage) (*RunView, error) {
	return s.invokeWithOptions(ctx, a, id, "", input, nil)
}

// InvokeEntry invokes a named top-level handler (e.g. a trigger handler
// such as on_github or on_feishu) on the application's live release.
// Empty or "main" invokes main(input) with full input/output schemas.
func (s *Service) InvokeEntry(ctx context.Context, a service.Actor, id, entry string, input json.RawMessage) (*RunView, error) {
	return s.invokeWithOptions(ctx, a, id, entry, input, nil)
}

// InvokeWithCredentials runs the published application with optional
// ephemeral caller-supplied credentials (for extensions configured with
// credential_mode "caller" or "workspace_or_caller"). Caller credentials
// are validated before worker dispatch and never persisted.
func (s *Service) InvokeWithCredentials(ctx context.Context, a service.Actor, id string, input json.RawMessage, creds CallerCredentials) (*RunView, error) {
	return s.invokeWithOptions(ctx, a, id, "", input, creds)
}

func (s *Service) invokeWithOptions(ctx context.Context, a service.Actor, id, entry string, input json.RawMessage, creds CallerCredentials) (*RunView, error) {
	startedAt := time.Now()
	effEntry := entry
	if effEntry == "" {
		effEntry = "main"
	}
	ctx, span := telemetry.Tracer().Start(ctx, "calcside.application.invoke",
		trace.WithAttributes(
			attribute.String("calcside.application.id", id),
			attribute.String("calcside.application.entry", effEntry),
		),
	)
	defer span.End()

	app, err := s.o.Access.Application(ctx, a, id, access.Run)
	if err != nil {
		span.RecordError(err)
		span.SetStatus(codes.Error, err.Error())
		return nil, err
	}
	span.SetAttributes(
		attribute.String("calcside.workspace.id", app.WorkspaceID),
		attribute.String("calcside.application.name", app.Name),
	)
	rep, pin, err := s.readyReplica(ctx, app)
	if err != nil {
		return nil, err
	}
	owner, err := s.owner(ctx, pin.UserID)
	if err != nil {
		return nil, err
	}
	rel, rerr := s.o.Store.GetServingRelease(ctx, app.WorkspaceID, rep.ReleaseID)
	if rerr != nil {
		return nil, fail(rerr)
	}
	ephemeralSecrets, err := ResolveCallerCredentials(rel.Spec, creds)
	if err != nil {
		return nil, err
	}
	var st *runsvc.Started
	if s.o.Runs != nil {
		st, err = s.o.Runs.Begin(ctx, app, rel, store.RunTriggerInvoke, a)
		if err != nil {
			return nil, err
		}
	}
	var slots []runtime.InterruptSlot
	var runID string
	if st != nil {
		slots, runID = st.Interrupts, st.Run.ID
	}
	invokeID := store.NewID("inv_")
	out, err := s.o.Runtime.Invoke(ctx, &runtime.InvokeRequest{
		InstanceID: rep.ID, Owner: owner,
		Actor:     runtime.Owner{UserID: a.UserID, Email: a.Email},
		ReleaseID: rep.ReleaseID, Generation: rep.Generation, Epoch: rep.Epoch,
		InvokeID: invokeID, Input: input, Entry: entry,
		RunID: runID, Step: 0, Interrupts: slots,
		Secrets: ephemeralSecrets,
	})
	if out != nil {
		s.o.Audit.RecordWorkspace(app.WorkspaceID, out.Audit)
	}
	if st != nil {
		oc, cerr := s.completeRun(ctx, st, invokeID, out, err)
		if cerr != nil {
			span.RecordError(cerr)
			span.SetStatus(codes.Error, cerr.Error())
			telemetry.RecordAppInvoke(ctx, telemetry.AppInvokeMetric{
				WorkspaceID: app.WorkspaceID, AppID: app.ID, Entry: effEntry,
				RunID: runID, Status: "error", DurationMs: time.Since(startedAt).Milliseconds(),
			})
			return nil, cerr
		}
		var res runtime.ProgramResult
		if out != nil {
			res = out.Result
		}
		rv := runView(oc, res)
		span.SetAttributes(
			attribute.String("calcside.run.id", rv.RunID),
			attribute.String("calcside.run.status", string(rv.RunStatus)),
		)
		if res.Error != nil {
			span.SetStatus(codes.Error, res.Error.Message)
		}
		telemetry.RecordAppInvoke(ctx, telemetry.AppInvokeMetric{
			WorkspaceID: app.WorkspaceID, AppID: app.ID, Entry: effEntry,
			RunID: rv.RunID, Status: string(rv.RunStatus), DurationMs: time.Since(startedAt).Milliseconds(),
		})
		return rv, nil
	}
	if err != nil {
		span.RecordError(err)
		span.SetStatus(codes.Error, err.Error())
		telemetry.RecordAppInvoke(ctx, telemetry.AppInvokeMetric{
			WorkspaceID: app.WorkspaceID, AppID: app.ID, Entry: effEntry,
			Status: "error", DurationMs: time.Since(startedAt).Milliseconds(),
		})
		return nil, fail(err)
	}
	if out == nil {
		return nil, fail(errNilResult)
	}
	stLabel := "succeeded"
	if out.Result.Error != nil {
		stLabel = "failed"
		span.SetStatus(codes.Error, out.Result.Error.Message)
	}
	telemetry.RecordAppInvoke(ctx, telemetry.AppInvokeMetric{
		WorkspaceID: app.WorkspaceID, AppID: app.ID, Entry: effEntry,
		Status: stLabel, DurationMs: time.Since(startedAt).Milliseconds(),
	})
	return runView(nil, out.Result), nil
}
