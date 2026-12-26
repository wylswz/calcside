package application

import (
	"encoding/json"
	"strings"
	"testing"

	"calcside/cmd/calcside/internal/service/sandbox"
)

func TestResolveCallerCredentialsMixedMode(t *testing.T) {
	// Mixed spec: ext.llm is workspace-managed, ext.github requires caller
	// credentials, ext.slack allows optional caller override.
	spec := json.RawMessage(`{
		"capabilities": {
			"ext": {
				"llm": {
					"source": "contrib/llm@0.1.0",
					"credential_mode": "workspace"
				},
				"github": {
					"source": "contrib/github@0.2.0",
					"credential_mode": "caller",
					"caller_secret_fields": ["token"],
					"caller_allowed_domains": ["api.github.com"]
				},
				"slack": {
					"source": "contrib/slack@0.1.0",
					"credential_mode": "workspace_or_caller",
					"caller_secret_fields": ["token"],
					"caller_allowed_domains": ["slack.com"]
				}
			}
		}
	}`)

	// 1. Missing required caller credential fails before worker dispatch.
	if _, err := ResolveCallerCredentials(spec, nil); err == nil || !strings.Contains(err.Error(), "missing_caller_credentials") || !strings.Contains(err.Error(), "github.token") {
		t.Fatalf("expected missing_caller_credentials for github.token, got %v", err)
	}

	// 2. Attempting to override workspace-managed ext.llm is rejected.
	_, err := ResolveCallerCredentials(spec, CallerCredentials{
		"llm":    {"api_key": "sk-attacker"},
		"github": {"token": "gho_user1"},
	})
	if err == nil || !strings.Contains(err.Error(), "workspace-managed") {
		t.Fatalf("expected workspace override rejection, got %v", err)
	}

	// 3. Valid mixed call: only github.token supplied (slack stays workspace-managed).
	secs, err := ResolveCallerCredentials(spec, CallerCredentials{
		"github": {"token": "gho_user1"},
	})
	if err != nil {
		t.Fatalf("valid mixed call failed: %v", err)
	}
	if len(secs) != 1 {
		t.Fatalf("expected 1 ephemeral secret, got %+v", secs)
	}
	if secs[0].Name != sandbox.CallerSecretName("github", "token") || secs[0].Value != "gho_user1" {
		t.Fatalf("unexpected secret: %+v", secs[0])
	}
	if len(secs[0].AllowedDomains) != 1 || secs[0].AllowedDomains[0] != "api.github.com" {
		t.Fatalf("expected domain allowlist api.github.com, got %v", secs[0].AllowedDomains)
	}

	// 4. Optional override on workspace_or_caller ext.slack succeeds with ConnSecretName.
	secs2, err := ResolveCallerCredentials(spec, CallerCredentials{
		"github": {"token": "gho_user2"},
		"slack":  {"token": "xoxb-user2"},
	})
	if err != nil {
		t.Fatalf("override call failed: %v", err)
	}
	if len(secs2) != 2 {
		t.Fatalf("expected 2 ephemeral secrets, got %+v", secs2)
	}
}
