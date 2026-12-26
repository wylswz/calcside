package trigger

import (
	"crypto/hmac"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"errors"
	"net/http"
	"slices"
	"strings"
)

type genericWebhookConfig struct {
	Events []string `json:"events,omitempty"`
}

type genericWebhookAdapter struct{}

func (*genericWebhookAdapter) Provider() string { return "generic_webhook" }

func (*genericWebhookAdapter) ValidateConfig(mode string, raw json.RawMessage) error {
	if mode != ModeWebhook {
		return errors.New("generic_webhook only supports webhook mode")
	}
	var cfg genericWebhookConfig
	if len(raw) > 0 && string(raw) != "null" {
		if err := json.Unmarshal(raw, &cfg); err != nil {
			return err
		}
	}
	return nil
}

func (*genericWebhookAdapter) VerifyWebhook(headers http.Header, body []byte, secret string, rawCfg json.RawMessage) (*WebhookEvent, error) {
	sig := strings.TrimSpace(headers.Get("X-Calcside-Signature-256"))
	if !strings.HasPrefix(sig, "sha256=") {
		return nil, errors.New("missing or invalid X-Calcside-Signature-256 header")
	}
	gotMAC, err := hex.DecodeString(strings.TrimPrefix(sig, "sha256="))
	if err != nil {
		return nil, errors.New("malformed signature")
	}
	mac := hmac.New(sha256.New, []byte(secret))
	mac.Write(body)
	if !hmac.Equal(gotMAC, mac.Sum(nil)) {
		return nil, errors.New("invalid webhook signature")
	}
	eventType := strings.TrimSpace(headers.Get("X-Calcside-Event"))
	if eventType == "" {
		eventType = "event"
	}
	deliveryID := strings.TrimSpace(headers.Get("X-Calcside-Delivery"))
	var cfg genericWebhookConfig
	if len(rawCfg) > 0 && string(rawCfg) != "null" {
		_ = json.Unmarshal(rawCfg, &cfg)
	}
	matched := len(cfg.Events) == 0 || slices.Contains(cfg.Events, eventType)
	payload := json.RawMessage(body)
	if !json.Valid(payload) {
		payload = json.RawMessage(`{}`)
	}
	return &WebhookEvent{
		DeliveryID: deliveryID,
		EventType:  eventType,
		Matched:    matched,
		Payload:    payload,
	}, nil
}
