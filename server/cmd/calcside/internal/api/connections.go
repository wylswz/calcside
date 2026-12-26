package api

import (
	"context"
	"encoding/json"
	"net/http"

	"calcside/cmd/calcside/internal/api/gen"
	connectionsvc "calcside/cmd/calcside/internal/service/connection"
	"calcside/internal/store"
)

type listConnectionsResp struct{ rawJSON }

func (r listConnectionsResp) VisitListConnectionsResponse(w http.ResponseWriter) error {
	return r.write(w)
}

type createConnectionResp struct{ rawJSON }

func (r createConnectionResp) VisitCreateConnectionResponse(w http.ResponseWriter) error {
	return r.write(w)
}

type getConnectionResp struct{ rawJSON }

func (r getConnectionResp) VisitGetConnectionResponse(w http.ResponseWriter) error {
	return r.write(w)
}

type updateConnectionResp struct{ rawJSON }

func (r updateConnectionResp) VisitUpdateConnectionResponse(w http.ResponseWriter) error {
	return r.write(w)
}

type deleteConnectionResp struct{ rawJSON }

func (r deleteConnectionResp) VisitDeleteConnectionResponse(w http.ResponseWriter) error {
	return r.write(w)
}

func (s *strictImpl) ListConnections(ctx context.Context, req gen.ListConnectionsRequestObject) (gen.ListConnectionsResponseObject, error) {
	ctx = realCtx(ctx)
	p, e := needAuth(ctx)
	if e != nil {
		return listConnectionsResp{*e}, nil
	}
	a, err := s.actor(ctx, p, req.Params.Workspace)
	if err != nil {
		return listConnectionsResp{fail(err)}, nil
	}
	if s.d.Connection == nil {
		return listConnectionsResp{rawJSON{http.StatusOK, map[string]any{"connections": []*store.ExtensionConnection{}}}}, nil
	}
	extFilter := ""
	if req.Params.Extension != nil {
		extFilter = *req.Params.Extension
	}
	rows, err := s.d.Connection.List(ctx, a, extFilter)
	if err != nil {
		return listConnectionsResp{fail(err)}, nil
	}
	return listConnectionsResp{rawJSON{http.StatusOK, map[string]any{"connections": rows}}}, nil
}

func (s *strictImpl) CreateConnection(ctx context.Context, req gen.CreateConnectionRequestObject) (gen.CreateConnectionResponseObject, error) {
	ctx = realCtx(ctx)
	p, e := needAuth(ctx)
	if e != nil {
		return createConnectionResp{*e}, nil
	}
	a, err := s.actor(ctx, p, req.Params.Workspace)
	if err != nil {
		return createConnectionResp{fail(err)}, nil
	}
	if req.Body == nil {
		return createConnectionResp{rawJSON{http.StatusBadRequest, map[string]any{"error": map[string]any{"code": "bad_request", "message": "request body required"}}}}, nil
	}
	var cfgRaw json.RawMessage
	if req.Body.Config != nil {
		cfgRaw, _ = json.Marshal(*req.Body.Config)
	}
	var secs map[string]string
	if req.Body.Secrets != nil {
		secs = *req.Body.Secrets
	}
	var domains []string
	if req.Body.AllowedDomains != nil {
		domains = *req.Body.AllowedDomains
	}
	sum := ""
	if req.Body.Sum != nil {
		sum = *req.Body.Sum
	}
	authType := ""
	if req.Body.AuthType != nil {
		authType = string(*req.Body.AuthType)
	}
	c, err := s.d.Connection.Create(ctx, a, connectionsvc.CreateRequest{
		Name:           string(req.Body.Name),
		Source:         req.Body.Source,
		Sum:            sum,
		AuthType:       authType,
		Config:         cfgRaw,
		Secrets:        secs,
		AllowedDomains: domains,
	})
	if err != nil {
		return createConnectionResp{fail(err)}, nil
	}
	return createConnectionResp{rawJSON{http.StatusCreated, map[string]any{"connection": c}}}, nil
}

func (s *strictImpl) GetConnection(ctx context.Context, req gen.GetConnectionRequestObject) (gen.GetConnectionResponseObject, error) {
	ctx = realCtx(ctx)
	p, e := needAuth(ctx)
	if e != nil {
		return getConnectionResp{*e}, nil
	}
	c, err := s.d.Connection.Get(ctx, actorOf(p), req.Id)
	if err != nil {
		return getConnectionResp{fail(err)}, nil
	}
	return getConnectionResp{rawJSON{http.StatusOK, map[string]any{"connection": c}}}, nil
}

func (s *strictImpl) UpdateConnection(ctx context.Context, req gen.UpdateConnectionRequestObject) (gen.UpdateConnectionResponseObject, error) {
	ctx = realCtx(ctx)
	p, e := needAuth(ctx)
	if e != nil {
		return updateConnectionResp{*e}, nil
	}
	if req.Body == nil {
		return updateConnectionResp{rawJSON{http.StatusBadRequest, map[string]any{"error": map[string]any{"code": "bad_request", "message": "request body required"}}}}, nil
	}
	var cfgRaw json.RawMessage
	if req.Body.Config != nil {
		cfgRaw, _ = json.Marshal(*req.Body.Config)
	}
	var secs map[string]string
	if req.Body.Secrets != nil {
		secs = *req.Body.Secrets
	}
	var namePtr *string
	if req.Body.Name != nil {
		s := string(*req.Body.Name)
		namePtr = &s
	}
	c, err := s.d.Connection.Update(ctx, actorOf(p), req.Id, connectionsvc.UpdateRequest{
		Name:           namePtr,
		Source:         req.Body.Source,
		Sum:            req.Body.Sum,
		Config:         cfgRaw,
		Secrets:        secs,
		AllowedDomains: req.Body.AllowedDomains,
	})
	if err != nil {
		return updateConnectionResp{fail(err)}, nil
	}
	return updateConnectionResp{rawJSON{http.StatusOK, map[string]any{"connection": c}}}, nil
}

func (s *strictImpl) DeleteConnection(ctx context.Context, req gen.DeleteConnectionRequestObject) (gen.DeleteConnectionResponseObject, error) {
	ctx = realCtx(ctx)
	p, e := needAuth(ctx)
	if e != nil {
		return deleteConnectionResp{*e}, nil
	}
	if err := s.d.Connection.Delete(ctx, actorOf(p), req.Id); err != nil {
		return deleteConnectionResp{fail(err)}, nil
	}
	return deleteConnectionResp{rawJSON{http.StatusOK, map[string]any{"ok": true}}}, nil
}
