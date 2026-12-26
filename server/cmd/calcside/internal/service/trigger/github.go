package trigger

import (
	"crypto/hmac"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"net/http"
	"slices"
	"strings"
)

type githubConfig struct {
	Events  []string `json:"events,omitempty"`
	Actions []string `json:"actions,omitempty"`
	Repo    string   `json:"repo,omitempty"`
}

type githubAdapter struct{}

func (*githubAdapter) Provider() string { return "github" }

func (*githubAdapter) ValidateConfig(mode string, raw json.RawMessage) error {
	var cfg githubConfig
	if len(raw) > 0 && string(raw) != "null" {
		if err := json.Unmarshal(raw, &cfg); err != nil {
			return fmt.Errorf("github trigger config must be a JSON object: %w", err)
		}
	}
	if mode == ModeSubscription && strings.TrimSpace(cfg.Repo) == "" {
		return errors.New("github subscription trigger requires config.repo (owner/repo)")
	}
	return nil
}

func (*githubAdapter) VerifyWebhook(headers http.Header, body []byte, secret string, rawCfg json.RawMessage) (*WebhookEvent, error) {
	sig := strings.TrimSpace(headers.Get("X-Hub-Signature-256"))
	if !strings.HasPrefix(sig, "sha256=") {
		return nil, errors.New("missing or invalid X-Hub-Signature-256 header")
	}
	gotHex := strings.TrimPrefix(sig, "sha256=")
	gotMAC, err := hex.DecodeString(gotHex)
	if err != nil {
		return nil, errors.New("malformed X-Hub-Signature-256 signature")
	}
	mac := hmac.New(sha256.New, []byte(secret))
	mac.Write(body)
	if !hmac.Equal(gotMAC, mac.Sum(nil)) {
		return nil, errors.New("invalid webhook signature")
	}

	eventType := strings.TrimSpace(headers.Get("X-GitHub-Event"))
	if eventType == "" {
		return nil, errors.New("missing X-GitHub-Event header")
	}
	deliveryID := strings.TrimSpace(headers.Get("X-GitHub-Delivery"))
	if eventType == "ping" {
		return &WebhookEvent{DeliveryID: deliveryID, EventType: "ping", Ping: true, Matched: false}, nil
	}

	var payloadObj struct {
		Action string `json:"action"`
	}
	_ = json.Unmarshal(body, &payloadObj)

	var cfg githubConfig
	if len(rawCfg) > 0 && string(rawCfg) != "null" {
		_ = json.Unmarshal(rawCfg, &cfg)
	}
	matched := true
	if len(cfg.Events) > 0 && !slices.Contains(cfg.Events, eventType) {
		matched = false
	}
	if matched && len(cfg.Actions) > 0 && !slices.Contains(cfg.Actions, payloadObj.Action) {
		matched = false
	}
	payload := json.RawMessage(body)
	if !json.Valid(payload) {
		payload = json.RawMessage(`{}`)
	}
	return &WebhookEvent{
		DeliveryID: deliveryID,
		EventType:  eventType,
		Action:     payloadObj.Action,
		Matched:    matched,
		Payload:    payload,
	}, nil
}
