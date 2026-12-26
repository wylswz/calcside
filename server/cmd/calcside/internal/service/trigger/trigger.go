// Package trigger implements a platform-neutral application trigger
// abstraction supporting webhook (push) and subscription/polling (pull)
// modes, with pluggable provider adapters (starting with GitHub and
// generic signed webhooks).
package trigger

import (
	"context"
	"crypto/rand"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"net/http"
	"regexp"
	"strings"
	"time"

	"calcside/cmd/calcside/internal/service"
	"calcside/cmd/calcside/internal/service/access"
	"calcside/cmd/calcside/internal/service/application"
	"calcside/cmd/calcside/internal/vaultcipher"
	"calcside/internal/runtime"
	"calcside/internal/store"
	"calcside/internal/types"
)

const (
	ModeWebhook      = "webhook"
	ModeSubscription = "subscription"
)

// Invoker dispatches a normalized trigger payload to an application's
// live release at the specified handler entry (satisfied by *application.Service).
type Invoker interface {
	InvokeEntry(ctx context.Context, a service.Actor, id, entry string, input json.RawMessage) (*application.RunView, error)
}

// WebhookEvent is the platform-neutral normalized result of verifying
// one inbound webhook request.
type WebhookEvent struct {
	DeliveryID           string
	EventType            string
	Action               string
	Ping                 bool
	Matched              bool
	Payload              json.RawMessage
	ChallengeBody        []byte
	ChallengeContentType string
}

// Adapter is the platform-neutral contract every trigger provider
// implements (GitHub, Linear, Slack, generic webhook, etc.).
type Adapter interface {
	Provider() string
	ValidateConfig(mode string, cfg json.RawMessage) error
	VerifyWebhook(headers http.Header, body []byte, secret string, cfg json.RawMessage) (*WebhookEvent, error)
}

type Service struct {
	st       store.Store
	access   *access.Checker
	cipher   *vaultcipher.Cipher
	invoker  Invoker
	adapters map[string]Adapter
	now      func() time.Time
}

func New(st store.Store, ac *access.Checker, cipher *vaultcipher.Cipher, invoker Invoker) *Service {
	s := &Service{
		st:       st,
		access:   ac,
		cipher:   cipher,
		invoker:  invoker,
		adapters: map[string]Adapter{},
		now:      time.Now,
	}
	s.RegisterAdapter(&githubAdapter{})
	s.RegisterAdapter(&feishuAdapter{})
	s.RegisterAdapter(&genericWebhookAdapter{})
	return s
}

func (s *Service) RegisterAdapter(a Adapter) {
	s.adapters[a.Provider()] = a
}

type CreateRequest struct {
	Name         string
	Provider     string
	Mode         string
	Handler      string
	ConnectionID string
	Config       json.RawMessage
	Enabled      *bool
}

type CreateResult struct {
	Trigger       *store.ApplicationTrigger `json:"trigger"`
	WebhookURL    string                    `json:"webhook_url,omitempty"`
	WebhookSecret string                    `json:"webhook_secret,omitempty"`
}

type UpdateRequest struct {
	Name         *string
	Handler      *string
	ConnectionID *string
	Config       json.RawMessage
	Enabled      *bool
}

type WebhookResult struct {
	Status               string `json:"status"`
	Ping                 bool   `json:"ping,omitempty"`
	DeliveryID           string `json:"delivery_id,omitempty"`
	RunID                string `json:"run_id,omitempty"`
	Handler              string `json:"handler,omitempty"`
	ChallengeBody        []byte `json:"-"`
	ChallengeContentType string `json:"-"`
}

var handlerNameRe = regexp.MustCompile(`^[a-zA-Z][a-zA-Z0-9_]{0,63}$`)

func normalizeHandler(h string) (string, error) {
	h = strings.TrimSpace(h)
	if h == "" {
		return "main", nil
	}
	if !handlerNameRe.MatchString(h) {
		return "", service.BadRequest("handler must be a public top-level function name ([a-zA-Z][a-zA-Z0-9_]{0,63})")
	}
	return h, nil
}

func triggerAAD(wsID, id string) string { return wsID + "/trigger/" + id }

func generateWebhookSecret() (string, error) {
	b := make([]byte, 32)
	if _, err := rand.Read(b); err != nil {
		return "", err
	}
	return "whsec_" + hex.EncodeToString(b), nil
}

func (s *Service) List(ctx context.Context, a service.Actor, appID string) ([]*store.ApplicationTrigger, error) {
	app, err := s.access.Application(ctx, a, appID, access.View)
	if err != nil {
		return nil, err
	}
	rows, err := s.st.ListApplicationTriggers(ctx, app.WorkspaceID, app.ID)
	if err != nil {
		return nil, service.Internal(err)
	}
	if rows == nil {
		rows = []*store.ApplicationTrigger{}
	}
	return rows, nil
}

func (s *Service) Create(ctx context.Context, a service.Actor, appID, publicOrigin string, req CreateRequest) (*CreateResult, error) {
	app, err := s.access.Application(ctx, a, appID, access.Configure)
	if err != nil {
		return nil, err
	}
	if !runtime.ValidPolicyName(req.Name) {
		return nil, service.BadRequest("trigger name must match [A-Za-z0-9][A-Za-z0-9_.-]{0,63}")
	}
	provider := strings.ToLower(strings.TrimSpace(req.Provider))
	adapter, ok := s.adapters[provider]
	if !ok {
		return nil, service.BadRequest("unsupported trigger provider %q", provider)
	}
	mode := strings.ToLower(strings.TrimSpace(req.Mode))
	if mode == "" {
		mode = ModeWebhook
	}
	if mode != ModeWebhook && mode != ModeSubscription {
		return nil, service.BadRequest("trigger mode must be webhook or subscription")
	}
	handler, err := normalizeHandler(req.Handler)
	if err != nil {
		return nil, err
	}
	cfg := req.Config
	if len(cfg) == 0 || string(cfg) == "null" {
		cfg = json.RawMessage(`{}`)
	}
	if err := adapter.ValidateConfig(mode, cfg); err != nil {
		return nil, service.BadRequest("%s", err.Error())
	}

	id := store.NewID(store.PrefixTrigger)
	var plainSecret string
	var encSecret []byte
	if mode == ModeWebhook {
		if s.cipher == nil {
			return nil, service.BadRequest("webhook triggers require --secret-key")
		}
		plainSecret, err = generateWebhookSecret()
		if err != nil {
			return nil, service.Internal(err)
		}
		encSecret, err = s.cipher.Seal([]byte(plainSecret), triggerAAD(app.WorkspaceID, id))
		if err != nil {
			return nil, service.Internal(err)
		}
	}
	enabled := true
	if req.Enabled != nil {
		enabled = *req.Enabled
	}
	tr := &store.ApplicationTrigger{
		ID:              id,
		WorkspaceID:     app.WorkspaceID,
		ApplicationID:   app.ID,
		UserID:          a.UserID,
		Name:            req.Name,
		Provider:        provider,
		Mode:            mode,
		Handler:         handler,
		ConnectionID:    req.ConnectionID,
		Config:          cfg,
		EncryptedSecret: encSecret,
		Enabled:         enabled,
	}
	if err := s.st.CreateApplicationTrigger(ctx, tr); err != nil {
		if errors.Is(err, store.ErrConflict) {
			return nil, service.Conflict("trigger with that name already exists on this application")
		}
		return nil, service.Internal(err)
	}
	res := &CreateResult{Trigger: tr}
	if mode == ModeWebhook {
		res.WebhookURL = strings.TrimRight(publicOrigin, "/") + "/api/v1/triggers/webhooks/" + tr.ID
		res.WebhookSecret = plainSecret
	}
	return res, nil
}

func (s *Service) Update(ctx context.Context, a service.Actor, triggerID string, req UpdateRequest) (*store.ApplicationTrigger, error) {
	tr, err := s.st.GetApplicationTrigger(ctx, triggerID)
	if err != nil {
		return nil, service.NotFound("trigger not found")
	}
	if _, err := s.access.Application(ctx, a, tr.ApplicationID, access.Configure); err != nil {
		return nil, err
	}
	if req.Name != nil && *req.Name != tr.Name {
		if !runtime.ValidPolicyName(*req.Name) {
			return nil, service.BadRequest("trigger name must match [A-Za-z0-9][A-Za-z0-9_.-]{0,63}")
		}
		tr.Name = *req.Name
	}
	if req.Handler != nil {
		h, err := normalizeHandler(*req.Handler)
		if err != nil {
			return nil, err
		}
		tr.Handler = h
	}
	if req.ConnectionID != nil {
		tr.ConnectionID = *req.ConnectionID
	}
	if len(req.Config) > 0 && string(req.Config) != "null" {
		if adapter, ok := s.adapters[tr.Provider]; ok {
			if err := adapter.ValidateConfig(tr.Mode, req.Config); err != nil {
				return nil, service.BadRequest("%s", err.Error())
			}
		}
		tr.Config = req.Config
	}
	if req.Enabled != nil {
		tr.Enabled = *req.Enabled
	}
	if err := s.st.UpdateApplicationTrigger(ctx, tr); err != nil {
		if errors.Is(err, store.ErrConflict) {
			return nil, service.Conflict("trigger with that name already exists on this application")
		}
		return nil, service.Internal(err)
	}
	return tr, nil
}

func (s *Service) Delete(ctx context.Context, a service.Actor, triggerID string) error {
	tr, err := s.st.GetApplicationTrigger(ctx, triggerID)
	if err != nil {
		return service.NotFound("trigger not found")
	}
	if _, err := s.access.Application(ctx, a, tr.ApplicationID, access.Configure); err != nil {
		return err
	}
	if err := s.st.DeleteApplicationTrigger(ctx, tr.ID); err != nil {
		return service.Internal(err)
	}
	return nil
}

func (s *Service) ListDeliveries(ctx context.Context, a service.Actor, triggerID string, limit int) ([]*store.TriggerDelivery, error) {
	tr, err := s.st.GetApplicationTrigger(ctx, triggerID)
	if err != nil {
		return nil, service.NotFound("trigger not found")
	}
	if _, err := s.access.Application(ctx, a, tr.ApplicationID, access.View); err != nil {
		return nil, err
	}
	rows, err := s.st.ListTriggerDeliveries(ctx, tr.ID, limit)
	if err != nil {
		return nil, service.Internal(err)
	}
	if rows == nil {
		rows = []*store.TriggerDelivery{}
	}
	return rows, nil
}

// HandleWebhook verifies an inbound signed webhook request, enforces
// delivery idempotency, records the delivery, and dispatches the
// normalized event envelope to the bound application's live release.
func (s *Service) HandleWebhook(ctx context.Context, triggerID string, headers http.Header, body []byte) (*WebhookResult, error) {
	tr, err := s.st.GetApplicationTrigger(ctx, triggerID)
	if err != nil {
		return nil, service.NotFound("trigger not found")
	}
	if tr.Mode != ModeWebhook {
		return nil, service.BadRequest("trigger %q is not a webhook trigger", tr.ID)
	}
	adapter, ok := s.adapters[tr.Provider]
	if !ok {
		return nil, service.Internal(fmt.Errorf("no adapter for provider %q", tr.Provider))
	}
	if s.cipher == nil || len(tr.EncryptedSecret) == 0 {
		return nil, service.Internal(errors.New("trigger secret unavailable"))
	}
	secretBytes, err := s.cipher.Open(tr.EncryptedSecret, triggerAAD(tr.WorkspaceID, tr.ID))
	if err != nil {
		return nil, service.Internal(err)
	}
	ev, err := adapter.VerifyWebhook(headers, body, string(secretBytes), tr.Config)
	if err != nil {
		return nil, service.Errf(types.ErrCodeUnauthorized, "%s", err.Error())
	}
	if ev.Ping {
		return &WebhookResult{
			Status:               "ok",
			Ping:                 true,
			DeliveryID:           ev.DeliveryID,
			ChallengeBody:        ev.ChallengeBody,
			ChallengeContentType: ev.ChallengeContentType,
		}, nil
	}
	if !tr.Enabled {
		return &WebhookResult{Status: "disabled", DeliveryID: ev.DeliveryID}, nil
	}

	delID := ev.DeliveryID
	if delID == "" {
		delID = store.NewID(store.PrefixDelivery)
	}
	rec := &store.TriggerDelivery{
		TriggerID:     tr.ID,
		WorkspaceID:   tr.WorkspaceID,
		ApplicationID: tr.ApplicationID,
		DeliveryID:    delID,
		EventType:     ev.EventType,
		Status:        "accepted",
	}
	if !ev.Matched {
		rec.Status = "filtered"
	}
	if err := s.st.RecordTriggerDelivery(ctx, rec); err != nil {
		if errors.Is(err, store.ErrConflict) {
			return &WebhookResult{Status: "deduplicated", DeliveryID: delID}, nil
		}
		return nil, service.Internal(err)
	}
	if !ev.Matched {
		return &WebhookResult{Status: "filtered", DeliveryID: delID}, nil
	}

	envelope, err := json.Marshal(map[string]any{
		"trigger_id":  tr.ID,
		"provider":    tr.Provider,
		"event_type":  ev.EventType,
		"action":      ev.Action,
		"delivery_id": delID,
		"received_at": s.now().UTC().Format(time.RFC3339),
		"payload":     json.RawMessage(ev.Payload),
	})
	if err != nil {
		_ = s.st.UpdateTriggerDelivery(ctx, rec.ID, "failed", "", err.Error())
		return nil, service.Internal(err)
	}

	// Dispatch as the trigger owner in the trigger's workspace against the live release's bound handler.
	handler := tr.Handler
	if handler == "" {
		handler = "main"
	}
	entry := ""
	if handler != "main" {
		entry = handler
	}
	actor := service.Actor{UserID: tr.UserID, WorkspaceID: tr.WorkspaceID, Kind: types.AuthSession}
	rv, invErr := s.invoker.InvokeEntry(ctx, actor, tr.ApplicationID, entry, envelope)
	if invErr != nil {
		_ = s.st.UpdateTriggerDelivery(ctx, rec.ID, "failed", "", invErr.Error())
		return &WebhookResult{Status: "failed", DeliveryID: delID, Handler: handler}, invErr
	}
	runID := ""
	if rv != nil {
		runID = rv.RunID
	}
	_ = s.st.UpdateTriggerDelivery(ctx, rec.ID, "dispatched", runID, "")
	return &WebhookResult{Status: "dispatched", DeliveryID: delID, RunID: runID, Handler: handler}, nil
}
