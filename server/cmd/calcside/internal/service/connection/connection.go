// Package connection manages workspace-scoped per-extension credential and
// configuration connections. Secret fields are sealed with the vault cipher
// and never returned over REST; non-secret config and allowed_domains live
// alongside them so extensions bind to a single named connection instead of
// hand-wiring global vault secrets.
package connection

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"net/http"
	"net/url"
	"slices"
	"sort"
	"strings"
	"sync"
	"time"

	"calcside/cmd/calcside/internal/service"
	"calcside/cmd/calcside/internal/service/access"
	"calcside/cmd/calcside/internal/vaultcipher"
	capext "calcside/internal/capability/ext"
	"calcside/internal/runtime"
	"calcside/internal/secrets"
	"calcside/internal/store"
	"calcside/internal/types"
)

// ExtPinner canonicalizes extension (source, sum) pairs and exposes
// manifest inspection (satisfied by *extensions.Repository).
type ExtPinner interface {
	Pin(ctx context.Context, source, sum string) (canonicalSource, pinnedSum string, err error)
	Manifest(ctx context.Context, source, sum string) (*capext.CapabilityManifest, error)
}

type Service struct {
	st          store.Store
	access      *access.Checker
	cipher      *vaultcipher.Cipher
	pinner      ExtPinner
	httpClient  *http.Client
	now         func() time.Time
	refreshMu   sync.Mutex
	refreshLock map[string]*sync.Mutex
}

func New(st store.Store, ac *access.Checker, cipher *vaultcipher.Cipher, pinner ExtPinner) *Service {
	return &Service{
		st:          st,
		access:      ac,
		cipher:      cipher,
		pinner:      pinner,
		httpClient:  &http.Client{Timeout: 15 * time.Second},
		now:         time.Now,
		refreshLock: map[string]*sync.Mutex{},
	}
}

// WithStore returns a shallow clone bound to a transaction store.
func (s *Service) WithStore(st store.Store, pinner ExtPinner) *Service {
	cp := &Service{
		st:          st,
		access:      access.New(st),
		cipher:      s.cipher,
		pinner:      s.pinner,
		httpClient:  s.httpClient,
		now:         s.now,
		refreshLock: map[string]*sync.Mutex{},
	}
	if pinner != nil {
		cp.pinner = pinner
	}
	return cp
}

type CreateRequest struct {
	Name           string
	Source         string
	Sum            string
	AuthType       string
	Config         json.RawMessage
	Secrets        map[string]string
	AllowedDomains []string
}

type UpdateRequest struct {
	Name           *string
	Source         *string
	Sum            *string
	Config         json.RawMessage
	Secrets        map[string]string
	AllowedDomains *[]string
}

// Resolved holds the runtime-ready non-secret config, effective domains,
// and (when decrypt=true) plaintext secret fields for one connection.
type Resolved struct {
	Connection     *store.ExtensionConnection
	Config         map[string]any
	Secrets        map[string]string
	SecretFields   []string
	AllowedDomains []string
}

func FamilyOf(source string) string {
	if i := strings.LastIndex(source, "@"); i > 0 {
		return source[:i]
	}
	return source
}

func (s *Service) List(ctx context.Context, a service.Actor, extensionFamily string) ([]*store.ExtensionConnection, error) {
	if err := s.access.Workspace(ctx, a, a.WorkspaceID, access.View); err != nil {
		return nil, err
	}
	rows, err := s.st.ListExtensionConnections(ctx, a.WorkspaceID, strings.TrimSpace(extensionFamily))
	if err != nil {
		return nil, service.Internal(err)
	}
	if rows == nil {
		rows = []*store.ExtensionConnection{}
	}
	return rows, nil
}

func (s *Service) Get(ctx context.Context, a service.Actor, id string) (*store.ExtensionConnection, error) {
	return s.access.ExtensionConnection(ctx, a, id, access.View)
}

func (s *Service) Create(ctx context.Context, a service.Actor, req CreateRequest) (*store.ExtensionConnection, error) {
	if err := s.access.Workspace(ctx, a, a.WorkspaceID, access.Configure); err != nil {
		return nil, err
	}
	if !runtime.ValidPolicyName(req.Name) {
		return nil, service.BadRequest("connection name must match [A-Za-z0-9][A-Za-z0-9_.-]{0,63}")
	}
	if strings.TrimSpace(req.Source) == "" {
		return nil, service.BadRequest("extension source is required")
	}
	authType := strings.TrimSpace(req.AuthType)
	if authType == "" {
		authType = "static"
	}
	if authType != "static" && authType != "oauth2" {
		return nil, service.BadRequest("auth_type must be static or oauth2")
	}

	canonical, pinned, manifest, err := s.inspectExtension(ctx, req.Source, req.Sum)
	if err != nil {
		return nil, err
	}
	nonSecretCfg, secretVals, secretFields, domains, err := s.preparePayload(manifest, authType, req.Config, req.Secrets, nil, req.AllowedDomains)
	if err != nil {
		return nil, err
	}
	id := store.NewID(store.PrefixConnection)
	enc, err := s.sealSecrets(a.WorkspaceID, id, secretVals)
	if err != nil {
		return nil, err
	}
	cfgBytes, err := json.Marshal(nonSecretCfg)
	if err != nil {
		return nil, service.Internal(err)
	}
	c := &store.ExtensionConnection{
		ID:               id,
		WorkspaceID:      a.WorkspaceID,
		UserID:           a.UserID,
		Name:             req.Name,
		ExtensionFamily:  FamilyOf(canonical),
		Source:           canonical,
		Sum:              pinned,
		AuthType:         authType,
		Config:           cfgBytes,
		EncryptedSecrets: enc,
		SecretFields:     secretFields,
		AllowedDomains:   domains,
	}
	if err := s.st.CreateExtensionConnection(ctx, c); err != nil {
		if errors.Is(err, store.ErrConflict) {
			return nil, service.Conflict("connection with that name already exists")
		}
		return nil, service.Internal(err)
	}
	return c, nil
}

func (s *Service) Update(ctx context.Context, a service.Actor, id string, req UpdateRequest) (*store.ExtensionConnection, error) {
	c, err := s.access.ExtensionConnection(ctx, a, id, access.Configure)
	if err != nil {
		return nil, err
	}
	if req.Name != nil && *req.Name != c.Name {
		if !runtime.ValidPolicyName(*req.Name) {
			return nil, service.BadRequest("connection name must match [A-Za-z0-9][A-Za-z0-9_.-]{0,63}")
		}
		c.Name = *req.Name
	}
	src := c.Source
	sum := c.Sum
	if req.Source != nil && *req.Source != "" {
		src = *req.Source
		sum = ""
	}
	if req.Sum != nil {
		sum = *req.Sum
	}
	canonical, pinned, manifest, err := s.inspectExtension(ctx, src, sum)
	if err != nil {
		return nil, err
	}
	existingSecrets, err := s.openSecrets(c.WorkspaceID, c.ID, c.EncryptedSecrets)
	if err != nil {
		return nil, err
	}
	rawCfg := c.Config
	if len(req.Config) > 0 && string(req.Config) != "null" {
		rawCfg = req.Config
	}
	domainsIn := c.AllowedDomains
	if req.AllowedDomains != nil {
		domainsIn = *req.AllowedDomains
	}
	nonSecretCfg, secretVals, secretFields, domains, err := s.preparePayload(manifest, c.AuthType, rawCfg, req.Secrets, existingSecrets, domainsIn)
	if err != nil {
		return nil, err
	}
	enc, err := s.sealSecrets(c.WorkspaceID, c.ID, secretVals)
	if err != nil {
		return nil, err
	}
	cfgBytes, err := json.Marshal(nonSecretCfg)
	if err != nil {
		return nil, service.Internal(err)
	}
	c.ExtensionFamily = FamilyOf(canonical)
	c.Source = canonical
	c.Sum = pinned
	c.Config = cfgBytes
	c.EncryptedSecrets = enc
	c.SecretFields = secretFields
	c.AllowedDomains = domains
	if err := s.st.UpdateExtensionConnection(ctx, c); err != nil {
		if errors.Is(err, store.ErrConflict) {
			return nil, service.Conflict("connection with that name already exists")
		}
		return nil, service.Internal(err)
	}
	return c, nil
}

func (s *Service) Delete(ctx context.Context, a service.Actor, id string) error {
	c, err := s.access.ExtensionConnection(ctx, a, id, access.Configure)
	if err != nil {
		return err
	}
	if err := s.st.DeleteExtensionConnection(ctx, c.ID); err != nil {
		return service.Internal(err)
	}
	return nil
}

// ResolveByName loads one workspace connection by name for runtime or
// descriptor inspection. Plaintext secrets are opened only when decrypt
// is true.
func (s *Service) ResolveByName(ctx context.Context, wsID, name string, decrypt bool) (*Resolved, error) {
	c, err := s.st.GetExtensionConnectionByName(ctx, wsID, name)
	if err != nil {
		if errors.Is(err, store.ErrNotFound) {
			return nil, service.Errf(types.ErrCodeBadSpec, "unknown connection %q", name)
		}
		return nil, service.Internal(err)
	}
	cfg := map[string]any{}
	if len(c.Config) > 0 {
		_ = json.Unmarshal(c.Config, &cfg)
	}
	res := &Resolved{
		Connection:     c,
		Config:         cfg,
		SecretFields:   slices.Clone(c.SecretFields),
		AllowedDomains: slices.Clone(c.AllowedDomains),
	}
	if decrypt && len(c.EncryptedSecrets) > 0 {
		opened, err := s.openSecrets(c.WorkspaceID, c.ID, c.EncryptedSecrets)
		if err != nil {
			return nil, err
		}
		if c.AuthType == "oauth2" {
			if err := s.maybeRefreshOAuth(ctx, c, cfg, opened); err != nil {
				return nil, err
			}
		}
		res.Secrets = opened
	}
	return res, nil
}

func (s *Service) inspectExtension(ctx context.Context, source, sum string) (string, string, *capext.CapabilityManifest, error) {
	if s.pinner == nil {
		return "", "", nil, service.Internal(errors.New("connection: extension pinner unavailable"))
	}
	canonical, pinned, err := s.pinner.Pin(ctx, source, sum)
	if err != nil {
		if errors.Is(err, store.ErrConflict) {
			return "", "", nil, service.Errf(types.ErrCodeConflict, "%s", err.Error())
		}
		return "", "", nil, service.Errf(types.ErrCodeBadSpec, "%s", err.Error())
	}
	m, err := s.pinner.Manifest(ctx, canonical, pinned)
	if err != nil {
		return "", "", nil, service.Errf(types.ErrCodeBadSpec, "%s", err.Error())
	}
	return canonical, pinned, m, nil
}

var oauthConfigKeys = map[string]bool{
	"oauth_authorization_url": true,
	"oauth_token_url":         true,
	"oauth_scopes":            true,
	"oauth_token_field":       true,
	"oauth_status":            true,
	"oauth_expires_at":        true,
	"oauth_granted_scopes":    true,
}

var oauthSecretKeys = map[string]bool{
	"oauth_client_id":     true,
	"oauth_client_secret": true,
	"oauth_access_token":  true,
	"oauth_refresh_token": true,
}

func (s *Service) preparePayload(m *capext.CapabilityManifest, authType string, rawCfg json.RawMessage, incomingSecrets, existingSecrets map[string]string, allowedDomains []string) (map[string]any, map[string]string, []string, []string, error) {
	cfgIn := map[string]any{}
	if len(rawCfg) > 0 && string(rawCfg) != "null" {
		if err := json.Unmarshal(rawCfg, &cfgIn); err != nil {
			return nil, nil, nil, nil, service.BadRequest("config must be a JSON object")
		}
	}
	fieldByName := map[string]capext.ConfigField{}
	for _, cf := range m.Config {
		fieldByName[cf.Name] = cf
	}
	nonSecret := map[string]any{}
	for k, v := range cfgIn {
		if authType == "oauth2" && oauthConfigKeys[k] {
			nonSecret[k] = v
			continue
		}
		cf, ok := fieldByName[k]
		if !ok {
			return nil, nil, nil, nil, service.BadRequest("unknown config field %q for extension %s", k, m.Name)
		}
		if cf.Type == "secret" {
			return nil, nil, nil, nil, service.BadRequest("secret field %q must be passed in secrets, not config", k)
		}
		nonSecret[k] = v
	}
	if authType == "oauth2" {
		if m.OAuth != nil {
			if _, ok := nonSecret["oauth_authorization_url"]; !ok && m.OAuth.AuthorizationURL != "" {
				nonSecret["oauth_authorization_url"] = m.OAuth.AuthorizationURL
			}
			if _, ok := nonSecret["oauth_token_url"]; !ok && m.OAuth.TokenURL != "" {
				nonSecret["oauth_token_url"] = m.OAuth.TokenURL
			}
			if _, ok := nonSecret["oauth_scopes"]; !ok && len(m.OAuth.DefaultScopes) > 0 {
				nonSecret["oauth_scopes"] = strings.Join(m.OAuth.DefaultScopes, " ")
			}
			if _, ok := nonSecret["oauth_token_field"]; !ok && m.OAuth.TokenField != "" {
				nonSecret["oauth_token_field"] = m.OAuth.TokenField
			}
		}
		if _, ok := nonSecret["oauth_token_field"]; !ok {
			nonSecret["oauth_token_field"] = "token"
		}
		if _, ok := nonSecret["oauth_status"]; !ok {
			nonSecret["oauth_status"] = "pending"
		}
	}
	mergedSecrets := map[string]string{}
	for k, v := range existingSecrets {
		if v == "" {
			continue
		}
		if authType == "oauth2" && oauthSecretKeys[k] {
			mergedSecrets[k] = v
			continue
		}
		if cf, ok := fieldByName[k]; ok && cf.Type == "secret" {
			mergedSecrets[k] = v
		}
	}
	for k, v := range incomingSecrets {
		isOAuthSec := authType == "oauth2" && oauthSecretKeys[k]
		cf, ok := fieldByName[k]
		if !isOAuthSec && (!ok || cf.Type != "secret") {
			return nil, nil, nil, nil, service.BadRequest("field %q is not a secret config field for extension %s", k, m.Name)
		}
		if len(v) > secrets.MaxValueBytes {
			return nil, nil, nil, nil, service.BadRequest("secret field %q exceeds max size", k)
		}
		if v == "" {
			delete(mergedSecrets, k)
		} else {
			mergedSecrets[k] = v
		}
	}
	// Only expose non-internal extension secret fields in SecretFields
	// so sandbox injection binds the extension's actual secret fields
	// (never oauth_client_secret / oauth_refresh_token).
	secretFields := make([]string, 0, len(mergedSecrets))
	for k := range mergedSecrets {
		if oauthSecretKeys[k] {
			continue
		}
		secretFields = append(secretFields, k)
	}
	sort.Strings(secretFields)

	domains := allowedDomains
	if len(domains) == 0 {
		domains = deriveAllowedDomains(m, nonSecret)
	}
	if len(domains) > 0 {
		if _, err := secrets.ValidateDomains(domains); err != nil {
			return nil, nil, nil, nil, service.BadRequest("allowed_domains: %s", err.Error())
		}
	} else if len(mergedSecrets) > 0 {
		return nil, nil, nil, nil, service.BadRequest("allowed_domains is required when secrets are configured and no base_url is present")
	}
	return nonSecret, mergedSecrets, secretFields, domains, nil
}

func deriveAllowedDomains(m *capext.CapabilityManifest, cfg map[string]any) []string {
	var candidates []string
	if bu, ok := cfg["base_url"].(string); ok && bu != "" {
		candidates = append(candidates, bu)
	}
	for _, cf := range m.Config {
		if cf.Name == "base_url" {
			if ds, ok := cf.Default.(string); ok && ds != "" {
				candidates = append(candidates, ds)
			}
		}
	}
	seen := map[string]bool{}
	var out []string
	for _, raw := range candidates {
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

func connAAD(wsID, id string) string { return wsID + "/conn/" + id }

func (s *Service) sealSecrets(wsID, id string, vals map[string]string) ([]byte, error) {
	if len(vals) == 0 {
		return nil, nil
	}
	if s.cipher == nil {
		return nil, service.BadRequest("connection secrets require --secret-key")
	}
	raw, err := json.Marshal(vals)
	if err != nil {
		return nil, service.Internal(err)
	}
	enc, err := s.cipher.Seal(raw, connAAD(wsID, id))
	if err != nil {
		return nil, service.Internal(fmt.Errorf("encrypt connection secrets: %w", err))
	}
	return enc, nil
}

func (s *Service) openSecrets(wsID, id string, enc []byte) (map[string]string, error) {
	if len(enc) == 0 {
		return map[string]string{}, nil
	}
	if s.cipher == nil {
		return nil, service.Internal(errors.New("connection secrets require --secret-key"))
	}
	raw, err := s.cipher.Open(enc, connAAD(wsID, id))
	if err != nil {
		return nil, service.Internal(fmt.Errorf("decrypt connection secrets: %w", err))
	}
	out := map[string]string{}
	if err := json.Unmarshal(raw, &out); err != nil {
		return nil, service.Internal(err)
	}
	return out, nil
}
