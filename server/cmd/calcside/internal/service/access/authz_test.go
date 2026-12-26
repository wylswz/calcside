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

func TestDelegatedIAMAdminAndSelfPermissionInspection(t *testing.T) {
	ctx := context.Background()
	st, err := store.Open(ctx, "sqlite", storetest.SQLite(t))
	if err != nil {
		t.Fatal(err)
	}
	defer st.Close()

	owner, _ := st.UpsertUserByEmail(ctx, "owner@corp.com", "Owner", "")
	iamUser, _ := st.UpsertUserByEmail(ctx, "iam@corp.com", "IAM Admin", "")
	devUser, _ := st.UpsertUserByEmail(ctx, "dev@corp.com", "Developer", "")
	wsID := store.PersonalWorkspaceID(owner.ID)
	_ = st.AddMember(ctx, &store.Member{WorkspaceID: wsID, UserID: iamUser.ID, Role: store.RoleViewer})
	_ = st.AddMember(ctx, &store.Member{WorkspaceID: wsID, UserID: devUser.ID, Role: store.RoleViewer})

	app := &store.Application{
		ID: store.NewID(store.PrefixApplication), WorkspaceID: wsID, UserID: owner.ID,
		Name: "payroll-app", Version: 1,
		Sections: []store.ApplicationSection{{ID: "main", Code: "def main(input): return input"}},
		Spec:     json.RawMessage(`{}`),
	}
	if err := st.CreateApplication(ctx, app); err != nil {
		t.Fatal(err)
	}

	checker := access.New(st)
	ownerActor := service.Actor{UserID: owner.ID, WorkspaceID: wsID, Kind: types.AuthSession}
	iamActor := service.Actor{UserID: iamUser.ID, WorkspaceID: wsID, Kind: types.AuthSession}
	devActor := service.Actor{UserID: devUser.ID, WorkspaceID: wsID, Kind: types.AuthSession}

	// 1. Every user (even a viewer) can inspect their own effective permissions.
	devSelf, err := checker.MyPermissions(ctx, devActor, wsID)
	if err != nil {
		t.Fatalf("dev MyPermissions: %v", err)
	}
	if len(devSelf.Permissions) != len(authz.WorkspacePermissionCatalog) {
		t.Fatalf("expected %d permissions in self view, got %d", len(authz.WorkspacePermissionCatalog), len(devSelf.Permissions))
	}
	// Viewer cannot inspect another user's permissions.
	if _, err := checker.UserPermissions(ctx, devActor, wsID, owner.ID); err == nil {
		t.Fatalf("viewer must not inspect another user's permissions")
	}

	// 2. Owner delegates `iam_admin` to iamUser -> managing user permissions is itself a permission!
	if _, err := checker.Grant(ctx, ownerActor, access.CreateGrantInput{
		WorkspaceID: wsID, ResourceType: authz.ResourceWorkspace, ResourceID: wsID,
		Relation: "iam_admin", SubjectID: iamUser.ID,
	}); err != nil {
		t.Fatalf("grant iam_admin: %v", err)
	}

	// 3. Delegated iamUser CAN inspect devUser's permissions and grant devUser `app_developer` on payroll-app,
	//    and CANNOT change compute quota (`manage_compute_quota` remains denied!).
	if _, err := checker.UserPermissions(ctx, iamActor, wsID, devUser.ID); err != nil {
		t.Fatalf("delegated iam_admin should inspect devUser permissions: %v", err)
	}
	okQuota, _ := checker.Can(ctx, iamActor, authz.Resource{Type: authz.ResourceWorkspace, ID: wsID}, authz.PermManageComputeQuota)
	if okQuota {
		t.Fatalf("iam_admin must NOT have manage_compute_quota")
	}
	if _, err := checker.Grant(ctx, iamActor, access.CreateGrantInput{
		WorkspaceID: wsID, ResourceType: authz.ResourceApplication, ResourceID: app.ID,
		Relation: "app_developer", SubjectID: devUser.ID,
	}); err != nil {
		t.Fatalf("delegated iam_admin should be able to grant app_developer: %v", err)
	}

	// 4. devUser with `app_developer` CAN edit/configure payroll-app, but CANNOT publish/release it!
	if _, err := checker.Application(ctx, devActor, app.ID, access.Configure); err != nil {
		t.Fatalf("app_developer should edit app: %v", err)
	}
	if _, err := checker.ApplicationRelease(ctx, devActor, app.ID); err == nil {
		t.Fatalf("app_developer must NOT be allowed to publish/release app")
	}

	// 5. Delegating `app_releaser` grants publish permission.
	if _, err := checker.Grant(ctx, iamActor, access.CreateGrantInput{
		WorkspaceID: wsID, ResourceType: authz.ResourceApplication, ResourceID: app.ID,
		Relation: "app_releaser", SubjectID: devUser.ID,
	}); err != nil {
		t.Fatalf("grant app_releaser: %v", err)
	}
	if _, err := checker.ApplicationRelease(ctx, devActor, app.ID); err != nil {
		t.Fatalf("app_releaser should be allowed to publish app: %v", err)
	}
}

func TestPrivateByDefaultAndResourceSharing(t *testing.T) {
	ctx := context.Background()
	st, err := store.Open(ctx, "sqlite", storetest.SQLite(t))
	if err != nil {
		t.Fatal(err)
	}
	defer st.Close()

	owner, _ := st.UpsertUserByEmail(ctx, "owner@team.com", "Owner", "")
	creator, _ := st.UpsertUserByEmail(ctx, "creator@team.com", "Creator", "")
	peer, _ := st.UpsertUserByEmail(ctx, "peer@team.com", "Peer Editor", "")
	wsID := store.PersonalWorkspaceID(owner.ID)
	_ = st.AddMember(ctx, &store.Member{WorkspaceID: wsID, UserID: creator.ID, Role: store.RoleEditor})
	_ = st.AddMember(ctx, &store.Member{WorkspaceID: wsID, UserID: peer.ID, Role: store.RoleEditor})

	app := &store.Application{
		ID: store.NewID(store.PrefixApplication), WorkspaceID: wsID, UserID: creator.ID,
		Name: "private-draft", Version: 1,
		Sections: []store.ApplicationSection{{ID: "main", Code: "def main(input): return input"}},
		Spec:     json.RawMessage(`{}`),
	}
	if err := st.CreateApplication(ctx, app); err != nil {
		t.Fatal(err)
	}

	checker := access.New(st)
	creatorActor := service.Actor{UserID: creator.ID, WorkspaceID: wsID, Kind: types.AuthSession}
	peerActor := service.Actor{UserID: peer.ID, WorkspaceID: wsID, Kind: types.AuthSession}
	appRes := authz.Resource{Type: authz.ResourceApplication, ID: app.ID}

	// 1. Private by default: creator sees it, peer editor does NOT!
	sh, err := checker.GetResourceSharing(ctx, creatorActor, authz.ResourceApplication, app.ID)
	if err != nil || sh.Visibility != store.VisibilityPrivate {
		t.Fatalf("expected private default visibility, got %+v err=%v", sh, err)
	}
	if ok, _ := checker.Can(ctx, creatorActor, appRes, authz.PermView); !ok {
		t.Fatalf("creator must see their own private app")
	}
	if ok, _ := checker.Can(ctx, peerActor, appRes, authz.PermView); ok {
		t.Fatalf("peer editor must NOT see creator's private app by default")
	}

	// 2. Creator explicitly shares app with peer as app_invoker -> peer can view & invoke, NOT delete.
	g, err := checker.ShareResource(ctx, creatorActor, authz.ResourceApplication, app.ID, "app_invoker", peer.ID, "")
	if err != nil {
		t.Fatalf("ShareResource: %v", err)
	}
	if ok, _ := checker.Can(ctx, peerActor, appRes, authz.PermInvoke); !ok {
		t.Fatalf("shared peer should be able to invoke")
	}
	if ok, _ := checker.Can(ctx, peerActor, appRes, authz.PermDelete); ok {
		t.Fatalf("app_invoker share must NOT grant delete")
	}

	// 3. Revoke share -> peer loses access again.
	if err := checker.RevokeResourceShare(ctx, creatorActor, authz.ResourceApplication, app.ID, g.ID); err != nil {
		t.Fatalf("RevokeResourceShare: %v", err)
	}
	if ok, _ := checker.Can(ctx, peerActor, appRes, authz.PermView); ok {
		t.Fatalf("revoked peer should lose access to private app")
	}

	// 4. Creator opens visibility to workspace -> peer editor now sees and can configure it!
	sh2, err := checker.SetResourceVisibility(ctx, creatorActor, authz.ResourceApplication, app.ID, store.VisibilityWorkspace)
	if err != nil || sh2.Visibility != store.VisibilityWorkspace {
		t.Fatalf("SetResourceVisibility workspace: %+v err=%v", sh2, err)
	}
	if ok, _ := checker.Can(ctx, peerActor, appRes, authz.PermConfigure); !ok {
		t.Fatalf("peer editor should be able to access workspace-open app")
	}
}
