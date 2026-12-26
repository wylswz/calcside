package sandbox

import (
	"context"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"maps"
	"net/url"
	"slices"
	"sort"
	"strings"

	"calcside/cmd/calcside/internal/service"
	capext "calcside/internal/capability/ext"
	"calcside/internal/secrets"
	"calcside/internal/types"
)

const (
	CredentialModeWorkspace         = "workspace"
	CredentialModeCaller            = "caller"
	CredentialModeWorkspaceOrCaller = "workspace_or_caller"
)

// CallerSecretName derives the deterministic secret placeholder name for
// a caller-supplied (end-user) credential field on one extension alias.
func CallerSecretName(alias, field string) string {
	sum := sha256.Sum256([]byte("caller\x00" + alias + "\x00" + field))
	return "EXT_CALLER_" + strings.ToUpper(hex.EncodeToString(sum[:24]))
}

// ConnSecretName exposes the deterministic secret placeholder name for a
// workspace connection field (also used when workspace_or_caller overrides).
func ConnSecretName(alias, field string) string {
	return connSecretName(alias, field)
}

// CallerCredentialRequirement describes one extension's credential
// ownership policy on a published application release.
type CallerCredentialRequirement struct {
	Alias          string   `json:"alias"`
	CredentialMode string   `json:"credential_mode"`
	SecretFields   []string `json:"secret_fields,omitempty"`
	AllowedDomains []string `json:"allowed_domains,omitempty"`
}

// ExtractCallerCredentialRequirements inspects a normalized/published
// spec and returns the credential ownership metadata for every configured
// extension alias.
func ExtractCallerCredentialRequirements(rawSpec json.RawMessage) ([]CallerCredentialRequirement, error) {
	if len(rawSpec) == 0 {
		return nil, nil
	}
	var spec struct {
		Capabilities struct {
			Ext map[string]struct {
				CredentialMode       string   `json:"credential_mode"`
				CallerSecretFields   []string `json:"caller_secret_fields"`
				CallerAllowedDomains []string `json:"caller_allowed_domains"`
			} `json:"ext"`
		} `json:"capabilities"`
	}
	if err := json.Unmarshal(rawSpec, &spec); err != nil {
		return nil, err
	}
	aliases := slices.Sorted(maps.Keys(spec.Capabilities.Ext))
	out := make([]CallerCredentialRequirement, 0, len(aliases))
	for _, alias := range aliases {
		e := spec.Capabilities.Ext[alias]
		mode := e.CredentialMode
		if mode == "" {
			mode = CredentialModeWorkspace
		}
		out = append(out, CallerCredentialRequirement{
			Alias:          alias,
			CredentialMode: mode,
			SecretFields:   slices.Clone(e.CallerSecretFields),
			AllowedDomains: slices.Clone(e.CallerAllowedDomains),
		})
	}
	return out, nil
}

// applyCallerCredentials validates capabilities.ext.<alias>.credential_mode
// and, for "caller" or "workspace_or_caller", records the required secret
// fields + effective allowed_domains on the spec. For "caller" mode it
// binds each manifest secret field to {{secrets.EXT_CALLER_<hash>}} so
// publishing requires zero workspace secrets and invoke supplies them
// ephemerally per request.
func (s *Service) applyCallerCredentials(ctx context.Context, raw []byte) ([]byte, error) {
	var spec map[string]json.RawMessage
	if err := json.Unmarshal(raw, &spec); err != nil || spec == nil {
		return raw, nil
	}
	rawCaps, ok := spec["capabilities"]
	if !ok || string(rawCaps) == "null" {
		return raw, nil
	}
	var caps map[string]json.RawMessage
	if err := json.Unmarshal(rawCaps, &caps); err != nil || caps == nil {
		return raw, nil
	}
	rawExt, ok := caps["ext"]
	if !ok || string(rawExt) == "null" {
		return raw, nil
	}
	var aliases map[string]json.RawMessage
	if err := json.Unmarshal(rawExt, &aliases); err != nil || aliases == nil {
		return raw, nil
	}

	changed := false
	for _, alias := range slices.Sorted(maps.Keys(aliases)) {
		var entry map[string]json.RawMessage
		if err := json.Unmarshal(aliases[alias], &entry); err != nil || entry == nil {
			continue
		}
		rawMode, hasMode := entry["credential_mode"]
		if !hasMode || string(rawMode) == "null" {
			continue
		}
		var mode string
		if err := json.Unmarshal(rawMode, &mode); err != nil {
			return nil, service.Errf(types.ErrCodeBadSpec, "ext.%s.credential_mode must be a string", alias)
		}
		mode = strings.TrimSpace(mode)
		if mode == "" || mode == CredentialModeWorkspace {
			continue
		}
		if mode != CredentialModeCaller && mode != CredentialModeWorkspaceOrCaller {
			return nil, service.Errf(types.ErrCodeBadSpec, "ext.%s.credential_mode must be workspace, caller, or workspace_or_caller", alias)
		}
		if s.manifests == nil {
			return nil, service.Errf(types.ErrCodeBadSpec, "ext.%s: manifest resolution unavailable for caller credentials", alias)
		}
		var source, sum string
		_ = json.Unmarshal(entry["source"], &source)
		_ = json.Unmarshal(entry["sum"], &sum)
		manifest, err := s.manifests.Manifest(ctx, source, sum)
		if err != nil {
			return nil, service.Errf(types.ErrCodeBadSpec, "ext.%s: cannot inspect manifest for caller credentials", alias)
		}
		cfg := map[string]any{}
		if rawCfg, ok := entry["config"]; ok && string(rawCfg) != "null" {
			if err := json.Unmarshal(rawCfg, &cfg); err != nil || cfg == nil {
				return nil, service.Errf(types.ErrCodeBadSpec, "ext.%s.config must be an object", alias)
			}
		}
		var secretFields []string
		for _, cf := range manifest.Config {
			if cf.Type == "secret" {
				secretFields = append(secretFields, cf.Name)
				if mode == CredentialModeCaller {
					cfg[cf.Name] = "{{secrets." + CallerSecretName(alias, cf.Name) + "}}"
				}
			}
		}
		sort.Strings(secretFields)
		var domains []string
		if rawDoms, ok := entry["caller_allowed_domains"]; ok && string(rawDoms) != "null" {
			_ = json.Unmarshal(rawDoms, &domains)
		}
		if len(domains) == 0 {
			domains = deriveDomainsFromManifestConfig(manifest, cfg)
		}
		if len(domains) > 0 {
			if _, err := secrets.ValidateDomains(domains); err != nil {
				return nil, service.Errf(types.ErrCodeBadSpec, "ext.%s.caller_allowed_domains: %s", alias, err.Error())
			}
		}
		entry["config"], _ = json.Marshal(cfg)
		entry["caller_secret_fields"], _ = json.Marshal(secretFields)
		entry["caller_allowed_domains"], _ = json.Marshal(domains)
		aliases[alias], _ = json.Marshal(entry)
		changed = true
	}
	if !changed {
		return raw, nil
	}
	caps["ext"], _ = json.Marshal(aliases)
	spec["capabilities"], _ = json.Marshal(caps)
	out, err := json.Marshal(spec)
	if err != nil {
		return nil, service.Internal(err)
	}
	return out, nil
}

func deriveDomainsFromManifestConfig(m *capext.CapabilityManifest, cfg map[string]any) []string {
	var cands []string
	if bu, ok := cfg["base_url"].(string); ok && bu != "" {
		cands = append(cands, bu)
	}
	for _, cf := range m.Config {
		if cf.Name == "base_url" {
			if ds, ok := cf.Default.(string); ok && ds != "" {
				cands = append(cands, ds)
			}
		}
	}
	seen := map[string]bool{}
	var out []string
	for _, raw := range cands {
		u, err := url.Parse(raw)
		if err != nil || u.Host == "" {
			continue
		}
		h := strings.ToLower(u.Host)
		if !seen[h] {
			seen[h] = true
			out = append(out, h)
		}
	}
	return out
}
