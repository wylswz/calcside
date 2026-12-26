package connection

import (
	"context"
	"crypto/rand"
	"crypto/sha256"
	"encoding/base64"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net/http"
	"net/url"
	"sort"
	"strings"
	"sync"
	"time"

	"calcside/cmd/calcside/internal/service"
	"calcside/cmd/calcside/internal/service/access"
	"calcside/internal/store"
)

const oauthStateAAD = "calcside/oauth/connection/state"
const oauthStateTTL = 10 * time.Minute
const oauthRefreshLeeway = 60 * time.Second

type oauthStatePayload struct {
	ConnectionID string `json:"cid"`
	WorkspaceID  string `json:"ws"`
	UserID       string `json:"uid"`
	CodeVerifier string `json:"cv"`
	RedirectURL  string `json:"ru"`
	ExpiresAt    int64  `json:"exp"`
	Nonce        string `json:"n"`
}

type OAuthStartResult struct {
	AuthorizeURL string `json:"authorize_url"`
	RedirectURL  string `json:"redirect_url"`
}

type oauthTokenResponse struct {
	AccessToken  string `json:"access_token"`
	RefreshToken string `json:"refresh_token"`
	TokenType    string `json:"token_type"`
	ExpiresIn    int64  `json:"expires_in"`
	Scope        string `json:"scope"`
	Error        string `json:"error"`
	ErrorDesc    string `json:"error_description"`
}

func randomURLSafe(nBytes int) (string, error) {
	b := make([]byte, nBytes)
	if _, err := rand.Read(b); err != nil {
		return "", err
	}
	return base64.RawURLEncoding.EncodeToString(b), nil
}

func pkceS256(verifier string) string {
	h := sha256.Sum256([]byte(verifier))
	return base64.RawURLEncoding.EncodeToString(h[:])
}

// StartOAuth initiates an OAuth 2.0 Authorization Code + PKCE flow for an
// oauth2-typed extension connection, returning the provider authorize URL.
func (s *Service) StartOAuth(ctx context.Context, a service.Actor, connID, redirectURL string) (*OAuthStartResult, error) {
	c, err := s.access.ExtensionConnection(ctx, a, connID, access.Configure)
	if err != nil {
		return nil, err
	}
	if c.AuthType != "oauth2" {
		return nil, service.BadRequest("connection %q is not configured for oauth2", c.Name)
	}
	if s.cipher == nil {
		return nil, service.BadRequest("oauth connections require --secret-key")
	}
	cfg := map[string]any{}
	_ = json.Unmarshal(c.Config, &cfg)
	authURL, _ := cfg["oauth_authorization_url"].(string)
	tokenURL, _ := cfg["oauth_token_url"].(string)
	scopes, _ := cfg["oauth_scopes"].(string)
	if authURL == "" || tokenURL == "" {
		return nil, service.BadRequest("connection is missing oauth_authorization_url or oauth_token_url")
	}
	secs, err := s.openSecrets(c.WorkspaceID, c.ID, c.EncryptedSecrets)
	if err != nil {
		return nil, err
	}
	clientID := secs["oauth_client_id"]
	if clientID == "" {
		return nil, service.BadRequest("connection is missing oauth_client_id")
	}
	verifier, err := randomURLSafe(32)
	if err != nil {
		return nil, service.Internal(err)
	}
	nonce, err := randomURLSafe(16)
	if err != nil {
		return nil, service.Internal(err)
	}
	stPayload := oauthStatePayload{
		ConnectionID: c.ID,
		WorkspaceID:  c.WorkspaceID,
		UserID:       a.UserID,
		CodeVerifier: verifier,
		RedirectURL:  redirectURL,
		ExpiresAt:    s.now().UTC().Add(oauthStateTTL).Unix(),
		Nonce:        nonce,
	}
	stRaw, _ := json.Marshal(stPayload)
	sealed, err := s.cipher.Seal(stRaw, oauthStateAAD)
	if err != nil {
		return nil, service.Internal(err)
	}
	stateStr := base64.RawURLEncoding.EncodeToString(sealed)

	u, err := url.Parse(authURL)
	if err != nil {
		return nil, service.BadRequest("invalid oauth_authorization_url: %s", err.Error())
	}
	q := u.Query()
	q.Set("response_type", "code")
	q.Set("client_id", clientID)
	q.Set("redirect_uri", redirectURL)
	q.Set("state", stateStr)
	q.Set("code_challenge", pkceS256(verifier))
	q.Set("code_challenge_method", "S256")
	if scopes != "" {
		q.Set("scope", scopes)
	}
	u.RawQuery = q.Encode()
	return &OAuthStartResult{
		AuthorizeURL: u.String(),
		RedirectURL:  redirectURL,
	}, nil
}

// CompleteOAuth validates the sealed state, exchanges the authorization
// code for tokens, and stores the sealed access/refresh tokens on the
// connection.
func (s *Service) CompleteOAuth(ctx context.Context, a service.Actor, stateStr, code string) (*store.ExtensionConnection, error) {
	if s.cipher == nil {
		return nil, service.BadRequest("oauth connections require --secret-key")
	}
	if stateStr == "" || code == "" {
		return nil, service.BadRequest("state and code are required")
	}
	rawSealed, err := base64.RawURLEncoding.DecodeString(stateStr)
	if err != nil {
		return nil, service.BadRequest("invalid oauth state")
	}
	rawState, err := s.cipher.Open(rawSealed, oauthStateAAD)
	if err != nil {
		return nil, service.BadRequest("invalid or tampered oauth state")
	}
	var st oauthStatePayload
	if err := json.Unmarshal(rawState, &st); err != nil {
		return nil, service.BadRequest("malformed oauth state")
	}
	if s.now().UTC().Unix() > st.ExpiresAt {
		return nil, service.BadRequest("oauth state expired — restart authorization")
	}
	if st.UserID != a.UserID {
		return nil, service.Forbidden("oauth state belongs to a different user")
	}
	c, err := s.access.ExtensionConnection(ctx, a, st.ConnectionID, access.Configure)
	if err != nil {
		return nil, err
	}
	cfg := map[string]any{}
	_ = json.Unmarshal(c.Config, &cfg)
	tokenURL, _ := cfg["oauth_token_url"].(string)
	tokenField, _ := cfg["oauth_token_field"].(string)
	if tokenField == "" {
		tokenField = "token"
	}
	secs, err := s.openSecrets(c.WorkspaceID, c.ID, c.EncryptedSecrets)
	if err != nil {
		return nil, err
	}
	form := url.Values{
		"grant_type":    {"authorization_code"},
		"code":          {code},
		"redirect_uri":  {st.RedirectURL},
		"client_id":     {secs["oauth_client_id"]},
		"code_verifier": {st.CodeVerifier},
	}
	if cs := secs["oauth_client_secret"]; cs != "" {
		form.Set("client_secret", cs)
	}
	tok, err := s.exchangeToken(ctx, tokenURL, form)
	if err != nil {
		return nil, err
	}
	return s.persistOAuthToken(ctx, c, cfg, secs, tokenField, tok)
}

// RevokeOAuth clears stored OAuth tokens from the connection and marks
// its status as disconnected.
func (s *Service) RevokeOAuth(ctx context.Context, a service.Actor, connID string) (*store.ExtensionConnection, error) {
	c, err := s.access.ExtensionConnection(ctx, a, connID, access.Configure)
	if err != nil {
		return nil, err
	}
	cfg := map[string]any{}
	_ = json.Unmarshal(c.Config, &cfg)
	tokenField, _ := cfg["oauth_token_field"].(string)
	if tokenField == "" {
		tokenField = "token"
	}
	secs, err := s.openSecrets(c.WorkspaceID, c.ID, c.EncryptedSecrets)
	if err != nil {
		return nil, err
	}
	delete(secs, "oauth_access_token")
	delete(secs, "oauth_refresh_token")
	delete(secs, tokenField)
	cfg["oauth_status"] = "disconnected"
	delete(cfg, "oauth_expires_at")
	delete(cfg, "oauth_granted_scopes")

	enc, err := s.sealSecrets(c.WorkspaceID, c.ID, secs)
	if err != nil {
		return nil, err
	}
	cfgBytes, _ := json.Marshal(cfg)
	c.Config = cfgBytes
	c.EncryptedSecrets = enc
	c.SecretFields = nonOAuthSecretFields(secs)
	if err := s.st.UpdateExtensionConnection(ctx, c); err != nil {
		return nil, service.Internal(err)
	}
	return c, nil
}

func (s *Service) connRefreshLock(connID string) *sync.Mutex {
	s.refreshMu.Lock()
	defer s.refreshMu.Unlock()
	if s.refreshLock == nil {
		s.refreshLock = map[string]*sync.Mutex{}
	}
	mu, ok := s.refreshLock[connID]
	if !ok {
		mu = &sync.Mutex{}
		s.refreshLock[connID] = mu
	}
	return mu
}

// maybeRefreshOAuth checks whether an OAuth connection's access token is
// expiring soon and refreshes it under a per-connection mutex so
// concurrent requests never race rotating refresh tokens.
func (s *Service) maybeRefreshOAuth(ctx context.Context, c *store.ExtensionConnection, cfg map[string]any, secs map[string]string) error {
	expStr, _ := cfg["oauth_expires_at"].(string)
	if expStr == "" {
		return nil
	}
	exp, err := time.Parse(time.RFC3339, expStr)
	if err != nil || s.now().UTC().Add(oauthRefreshLeeway).Before(exp) {
		return nil
	}
	mu := s.connRefreshLock(c.ID)
	mu.Lock()
	defer mu.Unlock()

	// Re-read from store in case another goroutine already refreshed it.
	fresh, err := s.st.GetExtensionConnection(ctx, c.ID)
	if err != nil {
		return service.Internal(err)
	}
	freshCfg := map[string]any{}
	_ = json.Unmarshal(fresh.Config, &freshCfg)
	freshSecs, err := s.openSecrets(fresh.WorkspaceID, fresh.ID, fresh.EncryptedSecrets)
	if err != nil {
		return err
	}
	if fe, ok := freshCfg["oauth_expires_at"].(string); ok && fe != "" {
		if t, perr := time.Parse(time.RFC3339, fe); perr == nil && s.now().UTC().Add(oauthRefreshLeeway).Before(t) {
			for k, v := range freshSecs {
				secs[k] = v
			}
			return nil
		}
	}
	rt := freshSecs["oauth_refresh_token"]
	if rt == "" {
		return service.BadRequest("oauth connection %q token expired and has no refresh_token — re-authorize in Connections", c.Name)
	}
	tokenURL, _ := freshCfg["oauth_token_url"].(string)
	tokenField, _ := freshCfg["oauth_token_field"].(string)
	if tokenField == "" {
		tokenField = "token"
	}
	form := url.Values{
		"grant_type":    {"refresh_token"},
		"refresh_token": {rt},
		"client_id":     {freshSecs["oauth_client_id"]},
	}
	if cs := freshSecs["oauth_client_secret"]; cs != "" {
		form.Set("client_secret", cs)
	}
	tok, err := s.exchangeToken(ctx, tokenURL, form)
	if err != nil {
		return err
	}
	if _, err := s.persistOAuthToken(ctx, fresh, freshCfg, freshSecs, tokenField, tok); err != nil {
		return err
	}
	for k, v := range freshSecs {
		secs[k] = v
	}
	return nil
}

func (s *Service) exchangeToken(ctx context.Context, tokenURL string, form url.Values) (*oauthTokenResponse, error) {
	req, err := http.NewRequestWithContext(ctx, http.MethodPost, tokenURL, strings.NewReader(form.Encode()))
	if err != nil {
		return nil, service.BadRequest("invalid oauth_token_url: %s", err.Error())
	}
	req.Header.Set("Content-Type", "application/x-www-form-urlencoded")
	req.Header.Set("Accept", "application/json")
	client := s.httpClient
	if client == nil {
		client = &http.Client{Timeout: 15 * time.Second}
	}
	resp, err := client.Do(req)
	if err != nil {
		return nil, service.BadRequest("oauth token exchange failed: %s", err.Error())
	}
	defer resp.Body.Close()
	body, err := io.ReadAll(io.LimitReader(resp.Body, 64<<10))
	if err != nil {
		return nil, service.Internal(err)
	}
	var tok oauthTokenResponse
	if err := json.Unmarshal(body, &tok); err != nil {
		// GitHub can return form-encoded responses if Accept is ignored.
		if vals, perr := url.ParseQuery(string(body)); perr == nil && vals.Get("access_token") != "" {
			tok.AccessToken = vals.Get("access_token")
			tok.RefreshToken = vals.Get("refresh_token")
			tok.Scope = vals.Get("scope")
			tok.TokenType = vals.Get("token_type")
		} else {
			return nil, service.BadRequest("oauth token endpoint returned invalid response (status %d)", resp.StatusCode)
		}
	}
	if resp.StatusCode >= 400 || tok.Error != "" {
		msg := tok.Error
		if tok.ErrorDesc != "" {
			msg += ": " + tok.ErrorDesc
		}
		if msg == "" {
			msg = fmt.Sprintf("status %d", resp.StatusCode)
		}
		return nil, service.BadRequest("oauth token exchange rejected: %s", msg)
	}
	if tok.AccessToken == "" {
		return nil, service.BadRequest("oauth token endpoint did not return access_token")
	}
	return &tok, nil
}

func (s *Service) persistOAuthToken(ctx context.Context, c *store.ExtensionConnection, cfg map[string]any, secs map[string]string, tokenField string, tok *oauthTokenResponse) (*store.ExtensionConnection, error) {
	secs["oauth_access_token"] = tok.AccessToken
	secs[tokenField] = tok.AccessToken
	if tok.RefreshToken != "" {
		secs["oauth_refresh_token"] = tok.RefreshToken
	}
	cfg["oauth_status"] = "connected"
	if tok.ExpiresIn > 0 {
		cfg["oauth_expires_at"] = s.now().UTC().Add(time.Duration(tok.ExpiresIn) * time.Second).Format(time.RFC3339)
	}
	if tok.Scope != "" {
		cfg["oauth_granted_scopes"] = tok.Scope
	}
	enc, err := s.sealSecrets(c.WorkspaceID, c.ID, secs)
	if err != nil {
		return nil, err
	}
	cfgBytes, _ := json.Marshal(cfg)
	c.Config = cfgBytes
	c.EncryptedSecrets = enc
	c.SecretFields = nonOAuthSecretFields(secs)
	if err := s.st.UpdateExtensionConnection(ctx, c); err != nil {
		return nil, service.Internal(err)
	}
	return c, nil
}

func nonOAuthSecretFields(secs map[string]string) []string {
	out := make([]string, 0, len(secs))
	for k, v := range secs {
		if v == "" || oauthSecretKeys[k] {
			continue
		}
		out = append(out, k)
	}
	sort.Strings(out)
	return out
}

// SetHTTPClient overrides the HTTP client used for OAuth token exchanges (for testing).
func (s *Service) SetHTTPClient(c *http.Client) { s.httpClient = c }

// SetNow overrides the clock used for OAuth expiry checks (for testing).
func (s *Service) SetNow(fn func() time.Time) { s.now = fn }

var _ = errors.New
