package compute_test

import (
	"context"
	"encoding/json"
	"errors"
	"testing"
	"time"

	_ "calcside/cmd/calcside/internal/gormstore"
	"calcside/cmd/calcside/internal/service"
	"calcside/cmd/calcside/internal/service/access"
	"calcside/cmd/calcside/internal/service/compute"
	"calcside/internal/store"
	"calcside/internal/store/storetest"
	"calcside/internal/types"
)

func assertErrCode(t *testing.T, err error, want types.APIErrorCode) {
	t.Helper()
	var se *service.Error
	if !errors.As(err, &se) {
		t.Fatalf("expected *service.Error with code %q, got %v", want, err)
	}
	if se.Code != want {
		t.Fatalf("expected code %q, got %q (%s)", want, se.Code, se.Msg)
	}
}

func TestEnvironmentsQuotaAndDeployments(t *testing.T) {
	ctx := context.Background()
	st, err := store.Open(ctx, "sqlite", storetest.SQLite(t))
	if err != nil {
		t.Fatalf("open store: %v", err)
	}
	defer st.Close()

	u, err := st.UpsertUserByEmail(ctx, "owner@example.com", "Owner", "")
	if err != nil {
		t.Fatalf("upsert user: %v", err)
	}
	wsID := store.PersonalWorkspaceID(u.ID)
	app := &store.Application{
		ID:          store.NewID(store.PrefixApplication),
		WorkspaceID: wsID,
		UserID:      u.ID,
		Name:        "triage-bot",
		Version:     1,
		Sections:    []store.ApplicationSection{{ID: "main", Code: "def main(input): return input"}},
		Spec:        json.RawMessage(`{}`),
	}
	if err := st.CreateApplication(ctx, app); err != nil {
		t.Fatalf("create app: %v", err)
	}

	acc := access.New(st)
	svc := compute.New(st, acc, time.Now)
	actor := service.Actor{UserID: u.ID, WorkspaceID: wsID, Kind: types.AuthSession}

	// 1. Default environments are auto-seeded (dev, debug, prod).
	envs, err := svc.ListEnvironments(ctx, actor, wsID)
	if err != nil {
		t.Fatalf("list envs: %v", err)
	}
	if len(envs) != 3 {
		t.Fatalf("expected 3 default envs, got %d", len(envs))
	}
	var prodEnv, debugEnv *store.Environment
	for _, e := range envs {
		if e.Name == "prod" {
			prodEnv = e
		}
		if e.Name == "debug" {
			debugEnv = e
		}
	}
	if prodEnv == nil || debugEnv == nil {
		t.Fatalf("missing default prod/debug envs")
	}

	// 2. Create custom staging environment.
	staging, err := svc.CreateEnvironment(ctx, actor, compute.CreateEnvironmentInput{
		WorkspaceID:        wsID,
		Name:               "staging",
		Kind:               store.EnvironmentKindDeploy,
		Description:        "Pre-production staging",
		EnvVars:            map[string]string{"LOG_LEVEL": "debug"},
		ConnectionBindings: map[string]string{"github": "conn_gh_staging"},
		AllowedEngineSizes: []string{"s", "m"},
		DefaultEngineSize:  "s",
	})
	if err != nil {
		t.Fatalf("create staging: %v", err)
	}

	// 3. Reject disallowed engine size in staging (xl not in [s, m]).
	_, err = svc.Deploy(ctx, actor, app.ID, compute.DeployInput{
		EnvironmentID: staging.ID,
		EngineSize:    "xl",
	})
	assertErrCode(t, err, types.ErrCodeBadRequest)

	// 4. Tight quota (6 units) allows deploying M (4 units) to prod, then rejects M (4 units) to staging (4+4 > 6).
	if _, err := svc.UpdateQuota(ctx, actor, wsID, compute.UpdateQuotaInput{
		MaxEngineUnits: 6,
		MaxDeployments: 10,
		MaxInstances:   10,
	}); err != nil {
		t.Fatalf("update quota: %v", err)
	}

	depProd, err := svc.Deploy(ctx, actor, app.ID, compute.DeployInput{
		EnvironmentID: prodEnv.ID,
		EngineSize:    "m",
	})
	if err != nil {
		t.Fatalf("deploy prod M: %v", err)
	}
	if depProd.EngineUnits != 4 {
		t.Fatalf("expected 4 units for M, got %d", depProd.EngineUnits)
	}

	_, err = svc.Deploy(ctx, actor, app.ID, compute.DeployInput{
		EnvironmentID: staging.ID,
		EngineSize:    "m",
	})
	assertErrCode(t, err, types.ErrCodeTooMany)

	// 5. Deploying S (2 units) to staging fits exactly (4 + 2 = 6).
	depStaging, err := svc.Deploy(ctx, actor, app.ID, compute.DeployInput{
		EnvironmentID: staging.ID,
		EngineSize:    "s",
	})
	if err != nil {
		t.Fatalf("deploy staging S: %v", err)
	}

	qs, err := svc.GetQuota(ctx, actor, wsID)
	if err != nil {
		t.Fatalf("get quota: %v", err)
	}
	if qs.UsedEngineUnits != 6 || qs.ActiveDeployments != 2 {
		t.Fatalf("unexpected quota usage: %+v", qs)
	}

	// 6. Deleting an environment with an active deployment is blocked.
	assertErrCode(t, svc.DeleteEnvironment(ctx, actor, staging.ID), types.ErrCodeConflict)

	// 7. Removing deployment releases quota and unblocks environment deletion.
	if err := svc.DeleteDeployment(ctx, actor, app.ID, depStaging.ID); err != nil {
		t.Fatalf("delete deployment: %v", err)
	}
	if err := svc.DeleteEnvironment(ctx, actor, staging.ID); err != nil {
		t.Fatalf("delete staging env: %v", err)
	}
	qs2, err := svc.GetQuota(ctx, actor, wsID)
	if err != nil {
		t.Fatalf("get quota after delete: %v", err)
	}
	if qs2.UsedEngineUnits != 4 || qs2.ActiveDeployments != 1 {
		t.Fatalf("expected 4 units / 1 dep after delete, got %+v", qs2)
	}
}
