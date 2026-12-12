package api

import (
	"context"
	"net/http"

	"calcside/cmd/calcside/internal/api/gen"
	"calcside/cmd/calcside/internal/auth"
	"calcside/cmd/calcside/internal/service"
	"calcside/internal/store"
	"calcside/internal/types"
)

func invitationDTO(inv *store.WorkspaceInvitation) gen.WorkspaceInvitation {
	out := gen.WorkspaceInvitation{
		Id:          inv.ID,
		WorkspaceId: inv.WorkspaceID,
		Kind:        gen.WorkspaceInvitationKind(inv.Kind),
		Email:       inv.Email,
		Role:        gen.MemberRole(string(inv.Role)),
		Status:      gen.WorkspaceInvitationStatus(inv.Status),
		CreatedAt:   inv.CreatedAt,
		ExpiresAt:   inv.ExpiresAt,
		RespondedAt: inv.RespondedAt,
	}
	if inv.InstanceID != "" {
		out.InstanceId = optStr(inv.InstanceID)
	}
	return out
}

// --- blind workspace & share invitations ---

type listWorkspaceInvitationsResp struct{ rawJSON }

func (r listWorkspaceInvitationsResp) VisitListWorkspaceInvitationsResponse(w http.ResponseWriter) error {
	return r.write(w)
}

func (s *strictImpl) ListWorkspaceInvitations(ctx context.Context, req gen.ListWorkspaceInvitationsRequestObject) (gen.ListWorkspaceInvitationsResponseObject, error) {
	ctx = realCtx(ctx)
	p, e := needAuth(ctx)
	if e != nil {
		return listWorkspaceInvitationsResp{*e}, nil
	}
	lst, err := s.d.Workspace.ListWorkspaceInvitations(ctx, actorOf(p), req.Id)
	if err != nil {
		return listWorkspaceInvitationsResp{fail(err)}, nil
	}
	out := make([]gen.WorkspaceInvitation, 0, len(lst))
	for _, inv := range lst {
		out = append(out, invitationDTO(inv))
	}
	return listWorkspaceInvitationsResp{rawJSON{200, gen.InvitationsResponse{Invitations: out}}}, nil
}

type createWorkspaceInvitationResp struct{ rawJSON }

func (r createWorkspaceInvitationResp) VisitCreateWorkspaceInvitationResponse(w http.ResponseWriter) error {
	return r.write(w)
}

func (s *strictImpl) CreateWorkspaceInvitation(ctx context.Context, req gen.CreateWorkspaceInvitationRequestObject) (gen.CreateWorkspaceInvitationResponseObject, error) {
	ctx = realCtx(ctx)
	p, e := needAuth(ctx)
	if e != nil {
		return createWorkspaceInvitationResp{*e}, nil
	}
	if req.Body == nil {
		return createWorkspaceInvitationResp{fail(service.Errf(types.ErrCodeBadRequest, "body required"))}, nil
	}
	inv, err := s.d.Workspace.InviteMember(ctx, actorOf(p), req.Id, req.Body.Email, types.Role(string(req.Body.Role)))
	if err != nil {
		return createWorkspaceInvitationResp{fail(err)}, nil
	}
	return createWorkspaceInvitationResp{rawJSON{202, gen.InvitationResponse{Invitation: invitationDTO(inv)}}}, nil
}

type revokeWorkspaceInvitationResp struct{ rawJSON }

func (r revokeWorkspaceInvitationResp) VisitRevokeWorkspaceInvitationResponse(w http.ResponseWriter) error {
	return r.write(w)
}

func (s *strictImpl) RevokeWorkspaceInvitation(ctx context.Context, req gen.RevokeWorkspaceInvitationRequestObject) (gen.RevokeWorkspaceInvitationResponseObject, error) {
	ctx = realCtx(ctx)
	p, e := needAuth(ctx)
	if e != nil {
		return revokeWorkspaceInvitationResp{*e}, nil
	}
	if err := s.d.Workspace.RevokeInvitation(ctx, actorOf(p), req.Id, req.InvId); err != nil {
		return revokeWorkspaceInvitationResp{fail(err)}, nil
	}
	return revokeWorkspaceInvitationResp{rawJSON{200, map[string]any{"ok": true}}}, nil
}

type listMyInvitationsResp struct{ rawJSON }

func (r listMyInvitationsResp) VisitListMyInvitationsResponse(w http.ResponseWriter) error {
	return r.write(w)
}

func (s *strictImpl) ListMyInvitations(ctx context.Context, _ gen.ListMyInvitationsRequestObject) (gen.ListMyInvitationsResponseObject, error) {
	ctx = realCtx(ctx)
	p, e := needAuth(ctx)
	if e != nil {
		return listMyInvitationsResp{*e}, nil
	}
	lst, err := s.d.Workspace.ListMyInvitations(ctx, actorOf(p))
	if err != nil {
		return listMyInvitationsResp{fail(err)}, nil
	}
	out := make([]gen.WorkspaceInvitation, 0, len(lst))
	for _, inv := range lst {
		out = append(out, invitationDTO(inv))
	}
	return listMyInvitationsResp{rawJSON{200, gen.InvitationsResponse{Invitations: out}}}, nil
}

type acceptInvitationResp struct{ rawJSON }

func (r acceptInvitationResp) VisitAcceptInvitationResponse(w http.ResponseWriter) error {
	return r.write(w)
}

func (s *strictImpl) AcceptInvitation(ctx context.Context, req gen.AcceptInvitationRequestObject) (gen.AcceptInvitationResponseObject, error) {
	ctx = realCtx(ctx)
	p, e := needAuth(ctx)
	if e != nil {
		return acceptInvitationResp{*e}, nil
	}
	inv, err := s.d.Workspace.RespondInvitation(ctx, actorOf(p), req.Id, true)
	if err != nil {
		return acceptInvitationResp{fail(err)}, nil
	}
	return acceptInvitationResp{rawJSON{200, gen.InvitationResponse{Invitation: invitationDTO(inv)}}}, nil
}

type declineInvitationResp struct{ rawJSON }

func (r declineInvitationResp) VisitDeclineInvitationResponse(w http.ResponseWriter) error {
	return r.write(w)
}

func (s *strictImpl) DeclineInvitation(ctx context.Context, req gen.DeclineInvitationRequestObject) (gen.DeclineInvitationResponseObject, error) {
	ctx = realCtx(ctx)
	p, e := needAuth(ctx)
	if e != nil {
		return declineInvitationResp{*e}, nil
	}
	inv, err := s.d.Workspace.RespondInvitation(ctx, actorOf(p), req.Id, false)
	if err != nil {
		return declineInvitationResp{fail(err)}, nil
	}
	return declineInvitationResp{rawJSON{200, gen.InvitationResponse{Invitation: invitationDTO(inv)}}}, nil
}

// --- operator admin control plane ---

func (s *strictImpl) needAdmin(ctx context.Context) (*auth.Principal, *rawJSON) {
	p, e := needAuth(ctx)
	if e != nil {
		return nil, e
	}
	if p.ViaKey() || p.User == nil || !p.User.IsAdmin {
		r := fail(service.Forbidden("administrator session required"))
		return nil, &r
	}
	if s.d.Admin == nil {
		r := fail(service.NotFound("admin control plane disabled"))
		return nil, &r
	}
	return p, nil
}

type adminInspectUserResp struct{ rawJSON }

func (r adminInspectUserResp) VisitAdminInspectUserResponse(w http.ResponseWriter) error {
	return r.write(w)
}

func (s *strictImpl) AdminInspectUser(ctx context.Context, req gen.AdminInspectUserRequestObject) (gen.AdminInspectUserResponseObject, error) {
	ctx = realCtx(ctx)
	if _, e := s.needAdmin(ctx); e != nil {
		return adminInspectUserResp{*e}, nil
	}
	res, err := s.d.Admin.InspectUser(ctx, req.Id)
	if err != nil {
		return adminInspectUserResp{fail(err)}, nil
	}
	return adminInspectUserResp{rawJSON{200, res}}, nil
}

type adminSuspendUserResp struct{ rawJSON }

func (r adminSuspendUserResp) VisitAdminSuspendUserResponse(w http.ResponseWriter) error {
	return r.write(w)
}

func (s *strictImpl) AdminSuspendUser(ctx context.Context, req gen.AdminSuspendUserRequestObject) (gen.AdminSuspendUserResponseObject, error) {
	ctx = realCtx(ctx)
	if _, e := s.needAdmin(ctx); e != nil {
		return adminSuspendUserResp{*e}, nil
	}
	reason := ""
	if req.Body != nil && req.Body.Reason != nil {
		reason = *req.Body.Reason
	}
	res, err := s.d.Admin.SuspendUser(ctx, req.Id, reason)
	if err != nil {
		return adminSuspendUserResp{fail(err)}, nil
	}
	return adminSuspendUserResp{rawJSON{200, res}}, nil
}

type adminRestoreUserResp struct{ rawJSON }

func (r adminRestoreUserResp) VisitAdminRestoreUserResponse(w http.ResponseWriter) error {
	return r.write(w)
}

func (s *strictImpl) AdminRestoreUser(ctx context.Context, req gen.AdminRestoreUserRequestObject) (gen.AdminRestoreUserResponseObject, error) {
	ctx = realCtx(ctx)
	if _, e := s.needAdmin(ctx); e != nil {
		return adminRestoreUserResp{*e}, nil
	}
	if err := s.d.Admin.RestoreUser(ctx, req.Id); err != nil {
		return adminRestoreUserResp{fail(err)}, nil
	}
	return adminRestoreUserResp{rawJSON{200, map[string]any{"ok": true}}}, nil
}

type adminRevokeUserCredentialsResp struct{ rawJSON }

func (r adminRevokeUserCredentialsResp) VisitAdminRevokeUserCredentialsResponse(w http.ResponseWriter) error {
	return r.write(w)
}

func (s *strictImpl) AdminRevokeUserCredentials(ctx context.Context, req gen.AdminRevokeUserCredentialsRequestObject) (gen.AdminRevokeUserCredentialsResponseObject, error) {
	ctx = realCtx(ctx)
	if _, e := s.needAdmin(ctx); e != nil {
		return adminRevokeUserCredentialsResp{*e}, nil
	}
	res, err := s.d.Admin.RevokeUserCredentials(ctx, req.Id)
	if err != nil {
		return adminRevokeUserCredentialsResp{fail(err)}, nil
	}
	return adminRevokeUserCredentialsResp{rawJSON{200, res}}, nil
}

type adminInspectWorkspaceResp struct{ rawJSON }

func (r adminInspectWorkspaceResp) VisitAdminInspectWorkspaceResponse(w http.ResponseWriter) error {
	return r.write(w)
}

func (s *strictImpl) AdminInspectWorkspace(ctx context.Context, req gen.AdminInspectWorkspaceRequestObject) (gen.AdminInspectWorkspaceResponseObject, error) {
	ctx = realCtx(ctx)
	if _, e := s.needAdmin(ctx); e != nil {
		return adminInspectWorkspaceResp{*e}, nil
	}
	res, err := s.d.Admin.InspectWorkspace(ctx, req.Id)
	if err != nil {
		return adminInspectWorkspaceResp{fail(err)}, nil
	}
	return adminInspectWorkspaceResp{rawJSON{200, res}}, nil
}

type adminSuspendWorkspaceResp struct{ rawJSON }

func (r adminSuspendWorkspaceResp) VisitAdminSuspendWorkspaceResponse(w http.ResponseWriter) error {
	return r.write(w)
}

func (s *strictImpl) AdminSuspendWorkspace(ctx context.Context, req gen.AdminSuspendWorkspaceRequestObject) (gen.AdminSuspendWorkspaceResponseObject, error) {
	ctx = realCtx(ctx)
	if _, e := s.needAdmin(ctx); e != nil {
		return adminSuspendWorkspaceResp{*e}, nil
	}
	reason := ""
	if req.Body != nil && req.Body.Reason != nil {
		reason = *req.Body.Reason
	}
	res, err := s.d.Admin.SuspendWorkspace(ctx, req.Id, reason)
	if err != nil {
		return adminSuspendWorkspaceResp{fail(err)}, nil
	}
	return adminSuspendWorkspaceResp{rawJSON{200, res}}, nil
}

type adminRestoreWorkspaceResp struct{ rawJSON }

func (r adminRestoreWorkspaceResp) VisitAdminRestoreWorkspaceResponse(w http.ResponseWriter) error {
	return r.write(w)
}

func (s *strictImpl) AdminRestoreWorkspace(ctx context.Context, req gen.AdminRestoreWorkspaceRequestObject) (gen.AdminRestoreWorkspaceResponseObject, error) {
	ctx = realCtx(ctx)
	if _, e := s.needAdmin(ctx); e != nil {
		return adminRestoreWorkspaceResp{*e}, nil
	}
	if err := s.d.Admin.RestoreWorkspace(ctx, req.Id); err != nil {
		return adminRestoreWorkspaceResp{fail(err)}, nil
	}
	return adminRestoreWorkspaceResp{rawJSON{200, map[string]any{"ok": true}}}, nil
}

type adminTerminateInstanceResp struct{ rawJSON }

func (r adminTerminateInstanceResp) VisitAdminTerminateInstanceResponse(w http.ResponseWriter) error {
	return r.write(w)
}

func (s *strictImpl) AdminTerminateInstance(ctx context.Context, req gen.AdminTerminateInstanceRequestObject) (gen.AdminTerminateInstanceResponseObject, error) {
	ctx = realCtx(ctx)
	if _, e := s.needAdmin(ctx); e != nil {
		return adminTerminateInstanceResp{*e}, nil
	}
	res, err := s.d.Admin.TerminateInstance(ctx, req.Id)
	if err != nil {
		return adminTerminateInstanceResp{fail(err)}, nil
	}
	return adminTerminateInstanceResp{rawJSON{200, res}}, nil
}
