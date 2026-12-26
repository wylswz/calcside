package access_test

import (
	"context"
	"encoding/json"
	"testing"

	_ "calcside/cmd/calcside/internal/gormstore"
	"calcside/cmd/calcside/internal/service"
	"calcside/cmd/calcside/internal/service/access"
	"calcside/internal/authz"
	"calcside/internal/store"
	"calcside/internal/store/storetest"
	"calcside/internal/types"
)

func TestFineGrainedGrantsPreventPrivilegeEscalation(t *testing.T) {
	ctx := context.Background()
	st, err := store.Open(ctx, "sqlite", storetest.SQLite(t))
	if err != nil {
		t.Fatal(err)
	}
	defer st.Close()

	owner, err := st.UpsertUserByEmail(ctx, "owner@acme.com", "Owner", "")
	if err != nil {
		t.Fatal(err)
	}
	viewer, err := st.UpsertUserByEmail(ctx, "viewer@acme.com", "Viewer", "")
	if err != nil {
		t.Fatal(err)
	}
	outsider, err := st.UpsertUserByEmail(ctx, "outsider@other.com", "Outsider", "")
	if err != nil {
		t.Fatal(err)
	}

	wsID := store.PersonalWorkspaceID(owner.ID)
	if err := st.AddMember(ctx, &store.Member{
		WorkspaceID: wsID, UserID: viewer.ID, Role: store.RoleViewer,
	}); err != nil {
		t.Fatal(err)
	}

	app1 := &store.Application{
		ID: store.NewID(store.PrefixApplication), WorkspaceID: wsID, UserID: owner.ID,
		Name: "finance-bot", Version: 1,
		Sections: []store.ApplicationSection{{ID: "main", Code: "def main(input): return input"}},
		Spec:     json.RawMessage(`{}`),
	}
	app2 := &store.Application{
		ID: store.NewID(store.PrefixApplication), WorkspaceID: wsID, UserID: owner.ID,
		Name: "hr-bot", Version: 1,
		Sections: []store.ApplicationSection{{ID: "main", Code: "def main(input): return input"}},
		Spec:     json.RawMessage(`{}`),
	}
	if err := st.CreateApplication(ctx, app1); err != nil {
		t.Fatal(err)
	}
	if err := st.CreateApplication(ctx, app2); err != nil {
		t.Fatal(err)
	}

	checker := access.New(st)
	ownerActor := service.Actor{UserID: owner.ID, WorkspaceID: wsID, Kind: types.AuthSession}
	viewerActor := service.Actor{UserID: viewer.ID, WorkspaceID: wsID, Kind: types.AuthSession}
	outsiderActor := service.Actor{UserID: outsider.ID, WorkspaceID: wsID, Kind: types.AuthSession}

	// 1. Before grant: viewer can View app1, cannot Run/Invoke or Configure app1; outsider sees neither.
	if _, err := checker.Application(ctx, viewerActor, app1.ID, access.Run); err == nil {
		t.Fatalf("viewer should not be able to invoke app1 before fine-grained grant")
	}
	if _, err := checker.Application(ctx, outsiderActor, app1.ID, access.View); err == nil {
		t.Fatalf("outsider must never see app1")
	}

	// 2. Non-owner (viewer) cannot create grants.
	if _, err := checker.Grant(ctx, viewerActor, access.CreateGrantInput{
		WorkspaceID: wsID, ResourceType: authz.ResourceApplication, ResourceID: app1.ID,
		Relation: "app_invoker", SubjectID: viewer.ID,
	}); err == nil {
		t.Fatalf("viewer must not be allowed to grant themselves permissions")
	}

	// 3. Owner grants viewer `app_invoker` on app1 ONLY.
	g, err := checker.Grant(ctx, ownerActor, access.CreateGrantInput{
		WorkspaceID: wsID, ResourceType: authz.ResourceApplication, ResourceID: app1.ID,
		Relation: "app_invoker", SubjectEmail: "viewer@acme.com",
	})
	if err != nil {
		t.Fatalf("owner grant failed: %v", err)
	}

	// 4. Viewer can now Run/Invoke app1, STILL cannot Configure app1, and STILL cannot Run app2!
	if _, err := checker.Application(ctx, viewerActor, app1.ID, access.Run); err != nil {
		t.Fatalf("viewer with app_invoker should be able to invoke app1: %v", err)
	}
	if _, err := checker.Application(ctx, viewerActor, app1.ID, access.Configure); err == nil {
		t.Fatalf("viewer with app_invoker must NOT be able to configure app1")
	}
	if _, err := checker.Application(ctx, viewerActor, app2.ID, access.Run); err == nil {
		t.Fatalf("app_invoker on app1 must NOT leak to app2")
	}

	// 5. BatchCan matches exact least-privilege expectations for UI guards.
	res, err := checker.BatchCan(ctx, viewerActor, []access.CapabilityCheckItem{
		{ResourceType: authz.ResourceApplication, ResourceID: app1.ID, Permission: authz.PermInvoke},
		{ResourceType: authz.ResourceApplication, ResourceID: app1.ID, Permission: authz.PermConfigure},
		{ResourceType: authz.ResourceApplication, ResourceID: app2.ID, Permission: authz.PermInvoke},
		{ResourceType: authz.ResourceWorkspace, ResourceID: wsID, Permission: authz.PermManage},
	})
	if err != nil {
		t.Fatalf("BatchCan: %v", err)
	}
	if !res[0].Allowed || res[1].Allowed || res[2].Allowed || res[3].Allowed {
		t.Fatalf("unexpected BatchCan verdicts: %+v", res)
	}

	// 6. Key ceiling still caps even when the underlying user has a grant (view-only key cannot invoke).
	viewOnlyKeyActor := service.Actor{
		UserID: viewer.ID, WorkspaceID: wsID, Kind: types.AuthAPIKey, KeyViewOnly: true,
	}
	okKey, err := checker.Can(ctx, viewOnlyKeyActor, authz.Resource{Type: authz.ResourceApplication, ID: app1.ID}, authz.PermInvoke)
	if err != nil || okKey {
		t.Fatalf("view-only key must be denied invoke even with user app_invoker grant")
	}

	// 7. Revoking grant immediately revokes invoke access on app1.
	if err := checker.RevokeGrant(ctx, ownerActor, wsID, g.ID); err != nil {
		t.Fatalf("RevokeGrant: %v", err)
	}
	if _, err := checker.Application(ctx, viewerActor, app1.ID, access.Run); err == nil {
		t.Fatalf("revoked grant should immediately deny invoke on app1")
	}
}
