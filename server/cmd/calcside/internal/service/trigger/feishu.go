package trigger

import (
	"crypto/sha256"
	"crypto/subtle"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"net/http"
	"slices"
	"strings"
)

type feishuConfig struct {
	Events []string `json:"events,omitempty"`
}

type feishuAdapter struct{}

func (*feishuAdapter) Provider() string { return "feishu" }

func (*feishuAdapter) ValidateConfig(mode string, raw json.RawMessage) error {
	var cfg feishuConfig
	if len(raw) > 0 && string(raw) != "null" {
		if err := json.Unmarshal(raw, &cfg); err != nil {
			return fmt.Errorf("feishu trigger config must be a JSON object: %w", err)
		}
	}
	return nil
}

// VerifyWebhook handles Feishu/Lark event callback v2.0 (and url_verification
// challenge handshake). Authentication accepts either:
//  1. X-Lark-Signature = sha256(timestamp + nonce + secret + body), OR
//  2. Verification token matching the trigger secret (body.token or header.token).
func (*feishuAdapter) VerifyWebhook(headers http.Header, body []byte, secret string, rawCfg json.RawMessage) (*WebhookEvent, error) {
	var env struct {
		Schema    string `json:"schema"`
		Type      string `json:"type"`
		Challenge string `json:"challenge"`
		Token     string `json:"token"`
		Header    struct {
			EventID   string `json:"event_id"`
			EventType string `json:"event_type"`
			Token     string `json:"token"`
		} `json:"header"`
	}
	if err := json.Unmarshal(body, &env); err != nil {
		return nil, errors.New("invalid Feishu JSON payload")
	}

	// Verify either X-Lark-Signature (when present) or Verification Token.
	sig := strings.TrimSpace(headers.Get("X-Lark-Signature"))
	if sig != "" {
		ts := headers.Get("X-Lark-Request-Timestamp")
		nonce := headers.Get("X-Lark-Request-Nonce")
		sum := sha256.Sum256([]byte(ts + nonce + secret + string(body)))
		want := hex.EncodeToString(sum[:])
		if subtle.ConstantTimeCompare([]byte(strings.ToLower(sig)), []byte(want)) != 1 {
			return nil, errors.New("invalid X-Lark-Signature")
		}
	} else {
		tok := env.Token
		if tok == "" {
			tok = env.Header.Token
		}
		if tok == "" || subtle.ConstantTimeCompare([]byte(tok), []byte(secret)) != 1 {
			return nil, errors.New("missing or invalid Feishu verification token / X-Lark-Signature")
		}
	}

	// Synchronous url_verification challenge handshake required by Feishu console.
	if env.Type == "url_verification" && env.Challenge != "" {
		chResp, _ := json.Marshal(map[string]string{"challenge": env.Challenge})
		return &WebhookEvent{
			EventType:            "url_verification",
			Ping:                 true,
			ChallengeBody:        chResp,
			ChallengeContentType: "application/json",
		}, nil
	}

	eventType := env.Header.EventType
	if eventType == "" {
		eventType = env.Type
	}
	if eventType == "" {
		eventType = "feishu.event"
	}
	var cfg feishuConfig
	if len(rawCfg) > 0 && string(rawCfg) != "null" {
		_ = json.Unmarshal(rawCfg, &cfg)
	}
	matched := len(cfg.Events) == 0 || slices.Contains(cfg.Events, eventType)
	return &WebhookEvent{
		DeliveryID: env.Header.EventID,
		EventType:  eventType,
		Matched:    matched,
		Payload:    json.RawMessage(body),
	}, nil
}
