package sandbox

import (
	"context"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"maps"
	"slices"
	"strings"

	"calcside/cmd/calcside/internal/service"
	"calcside/cmd/calcside/internal/service/connection"
	"calcside/internal/runtime"
	"calcside/internal/types"
)

// ConnectionResolver resolves a workspace-scoped named extension
// connection (satisfied by *connection.Service).
type ConnectionResolver interface {
	ResolveByName(ctx context.Context, wsID, name string, decrypt bool) (*connection.Resolved, error)
}

func connSecretName(alias, field string) string {
	sum := sha256.Sum256([]byte("conn\x00" + alias + "\x00" + field))
	return "EXT_CONN_" + strings.ToUpper(hex.EncodeToString(sum[:24]))
}

// ResolveSpecConnections resolves all capabilities.ext.<alias>.connection
// secrets from a published/pinned spec for replica preparation.
func ResolveSpecConnections(ctx context.Context, resolver ConnectionResolver, wsID string, raw []byte) ([]runtime.Secret, error) {
	s := &Service{connections: resolver}
	_, secs, err := s.applyConnections(ctx, wsID, raw, true)
	return secs, err
}

// applyConnections inspects capabilities.ext[alias].connection references,
// validates that each connection matches the extension's family, merges
// non-secret config defaults, injects deterministic {{secrets.EXT_CONN_...}}
// placeholders for secret fields, and returns the resolved runtime.Secrets
// (populated only when resolve is true).
func (s *Service) applyConnections(ctx context.Context, wsID string, raw []byte, resolve bool) ([]byte, []runtime.Secret, error) {
	var spec map[string]json.RawMessage
	if err := json.Unmarshal(raw, &spec); err != nil || spec == nil {
		return raw, nil, nil
	}
	rawCaps, ok := spec["capabilities"]
	if !ok || string(rawCaps) == "null" {
		return raw, nil, nil
	}
	var caps map[string]json.RawMessage
	if err := json.Unmarshal(rawCaps, &caps); err != nil || caps == nil {
		return raw, nil, nil
	}
	rawExt, ok := caps["ext"]
	if !ok || string(rawExt) == "null" {
		return raw, nil, nil
	}
	var aliases map[string]json.RawMessage
	if err := json.Unmarshal(rawExt, &aliases); err != nil || aliases == nil {
		return raw, nil, nil
	}

	changed := false
	var connSecrets []runtime.Secret

	for _, alias := range slices.Sorted(maps.Keys(aliases)) {
		var entry map[string]json.RawMessage
		if err := json.Unmarshal(aliases[alias], &entry); err != nil || entry == nil {
			continue
		}
		rawConn, hasConn := entry["connection"]
		if !hasConn || string(rawConn) == "null" {
			continue
		}
		var connName string
		if err := json.Unmarshal(rawConn, &connName); err != nil {
			return nil, nil, service.Errf(types.ErrCodeBadSpec, "ext.%s.connection must be a string", alias)
		}
		connName = strings.TrimSpace(connName)
		if connName == "" {
			continue
		}
		if s.connections == nil {
			return nil, nil, service.Errf(types.ErrCodeBadSpec, "ext.%s: extension connections are unavailable", alias)
		}
		res, err := s.connections.ResolveByName(ctx, wsID, connName, resolve)
		if err != nil {
			return nil, nil, err
		}
		var source string
		_ = json.Unmarshal(entry["source"], &source)
		if source != "" && connection.FamilyOf(source) != res.Connection.ExtensionFamily {
			return nil, nil, service.Errf(types.ErrCodeBadSpec, "ext.%s: connection %q belongs to %s, not %s",
				alias, connName, res.Connection.ExtensionFamily, connection.FamilyOf(source))
		}
		cfg := map[string]any{}
		if rawCfg, ok := entry["config"]; ok && string(rawCfg) != "null" {
			if err := json.Unmarshal(rawCfg, &cfg); err != nil || cfg == nil {
				return nil, nil, service.Errf(types.ErrCodeBadSpec, "ext.%s.config must be an object", alias)
			}
		}
		// Apply connection's non-secret config defaults without overriding
		// explicit per-spec values.
		for k, v := range res.Config {
			if _, exists := cfg[k]; !exists {
				cfg[k] = v
			}
		}
		// Bind each secret field to a deterministic placeholder and ship
		// the decrypted secret in runtime.Secrets when resolve is true.
		for _, field := range res.SecretFields {
			secName := connSecretName(alias, field)
			cfg[field] = "{{secrets." + secName + "}}"
			if resolve {
				if val, ok := res.Secrets[field]; ok {
					connSecrets = append(connSecrets, runtime.Secret{
						Name:           secName,
						Value:          val,
						AllowedDomains: res.AllowedDomains,
						Source:         types.SecretVault,
					})
				}
			}
		}
		cfgBytes, err := json.Marshal(cfg)
		if err != nil {
			return nil, nil, service.Internal(err)
		}
		entry["config"] = cfgBytes
		entryBytes, err := json.Marshal(entry)
		if err != nil {
			return nil, nil, service.Internal(err)
		}
		aliases[alias] = entryBytes
		changed = true
	}

	if !changed {
		return raw, nil, nil
	}
	extBytes, err := json.Marshal(aliases)
	if err != nil {
		return nil, nil, service.Internal(err)
	}
	caps["ext"] = extBytes
	capsBytes, err := json.Marshal(caps)
	if err != nil {
		return nil, nil, service.Internal(err)
	}
	spec["capabilities"] = capsBytes
	out, err := json.Marshal(spec)
	if err != nil {
		return nil, nil, service.Internal(err)
	}
	return out, connSecrets, nil
}
