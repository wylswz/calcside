package application

import (
	"encoding/json"
	"fmt"
	"sort"
	"strings"

	"calcside/cmd/calcside/internal/service"
	"calcside/cmd/calcside/internal/service/sandbox"
	"calcside/internal/runtime"
	"calcside/internal/secrets"
	"calcside/internal/types"
)

// CallerCredentials maps extension alias -> secret field -> plaintext value
// supplied ephemerally by the caller on one invocation.
type CallerCredentials map[string]map[string]string

// ResolveCallerCredentials validates caller-supplied credentials against
// the published release spec's per-extension credential_mode policies and
// builds ephemeral runtime.Secrets scoped to each extension's allowed_domains.
//
// Policy:
//   - "workspace" (default): caller MUST NOT override credentials.
//   - "caller": caller MUST supply every declared secret field.
//   - "workspace_or_caller": caller MAY supply secret fields to override the
//     workspace connection for this invocation only.
func ResolveCallerCredentials(rawSpec json.RawMessage, creds CallerCredentials) ([]runtime.Secret, error) {
	reqs, err := sandbox.ExtractCallerCredentialRequirements(rawSpec)
	if err != nil {
		return nil, service.Internal(err)
	}
	reqByAlias := make(map[string]sandbox.CallerCredentialRequirement, len(reqs))
	for _, r := range reqs {
		reqByAlias[r.Alias] = r
	}
	// Reject credentials targeting unknown or workspace-only extensions.
	for alias, fields := range creds {
		if len(fields) == 0 {
			continue
		}
		req, ok := reqByAlias[alias]
		if !ok {
			return nil, service.BadRequest("credentials: unknown extension alias %q", alias)
		}
		if req.CredentialMode == sandbox.CredentialModeWorkspace {
			return nil, service.BadRequest("credentials: extension %q uses workspace-managed credentials and cannot be overridden by callers", alias)
		}
	}

	var out []runtime.Secret
	var missing []string

	for _, req := range reqs {
		supplied := creds[req.Alias]
		switch req.CredentialMode {
		case sandbox.CredentialModeCaller:
			for _, field := range req.SecretFields {
				val := ""
				if supplied != nil {
					val = supplied[field]
				}
				if val == "" {
					missing = append(missing, req.Alias+"."+field)
					continue
				}
				if len(val) > secrets.MaxValueBytes {
					return nil, service.BadRequest("credentials.%s.%s exceeds max secret size", req.Alias, field)
				}
				out = append(out, runtime.Secret{
					Name:           sandbox.CallerSecretName(req.Alias, field),
					Value:          val,
					AllowedDomains: req.AllowedDomains,
					Source:         types.SecretInline,
				})
			}
		case sandbox.CredentialModeWorkspaceOrCaller:
			if len(supplied) == 0 {
				continue
			}
			allowed := map[string]bool{}
			for _, f := range req.SecretFields {
				allowed[f] = true
			}
			for field, val := range supplied {
				if !allowed[field] {
					return nil, service.BadRequest("credentials: unknown secret field %q for extension %q", field, req.Alias)
				}
				if val == "" {
					continue
				}
				if len(val) > secrets.MaxValueBytes {
					return nil, service.BadRequest("credentials.%s.%s exceeds max secret size", req.Alias, field)
				}
				out = append(out, runtime.Secret{
					Name:           sandbox.ConnSecretName(req.Alias, field),
					Value:          val,
					AllowedDomains: req.AllowedDomains,
					Source:         types.SecretInline,
				})
			}
		}
	}

	if len(missing) > 0 {
		sort.Strings(missing)
		return nil, service.Errf(types.ErrCodeBadRequest, "missing_caller_credentials: %s", strings.Join(missing, ", "))
	}
	return out, nil
}

// ParseCallerCredentialsHeader decodes the JSON X-Calcside-Credentials header.
func ParseCallerCredentialsHeader(raw string) (CallerCredentials, error) {
	raw = strings.TrimSpace(raw)
	if raw == "" {
		return nil, nil
	}
	var creds CallerCredentials
	if err := json.Unmarshal([]byte(raw), &creds); err != nil {
		return nil, fmt.Errorf("X-Calcside-Credentials must be a JSON object mapping extension alias to secret fields")
	}
	return creds, nil
}
