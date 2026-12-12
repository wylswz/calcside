package gcp

import (
	"context"
	"encoding/base64"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net/http"
	"net/url"
	"strings"

	"calcside/internal/cloud"
)

// SecretManagerClient is the narrow interface for Secret Manager reads.
type SecretManagerClient interface {
	AccessLatest(ctx context.Context, project, secretID string) ([]byte, error)
}

// SecretSourceOptions configures GCP Secret Manager access.
type SecretSourceOptions struct {
	Project string
	Prefix  string
	// Client overrides the default ADC HTTP client (primarily for tests).
	Client SecretManagerClient
}

// SecretSource implements cloud.SecretSource using GCP Secret Manager with
// strictly disjoint naming prefixes for operator vs tenant-scoped secrets.
type SecretSource struct {
	project string
	prefix  string
	client  SecretManagerClient
}

// NewSecretSource validates configuration, rejects static credentials when
// initializing ADC, and returns a Secret Manager cloud.SecretSource.
func NewSecretSource(ctx context.Context, opts SecretSourceOptions) (*SecretSource, error) {
	cfg := cloud.ProviderConfig{
		SecretSource:    cloud.ProviderGCP,
		GCPProject:      opts.Project,
		GCPSecretPrefix: opts.Prefix,
	}
	if err := cfg.NormalizeAndValidate(); err != nil {
		return nil, err
	}
	client := opts.Client
	if client == nil {
		hc, err := NewADCHTTPClient(ctx, "https://www.googleapis.com/auth/cloud-platform")
		if err != nil {
			return nil, err
		}
		client = &httpSecretManagerClient{
			httpClient: hc,
			baseURL:    "https://secretmanager.googleapis.com/v1",
		}
	}
	return &SecretSource{
		project: opts.Project,
		prefix:  cfg.GCPSecretPrefix,
		client:  client,
	}, nil
}

// OperatorSecretID returns the deterministic GCP Secret Manager secret ID used
// for an operator logical secret.
func (s *SecretSource) OperatorSecretID(ref cloud.OperatorSecretRef) string {
	clean := strings.NewReplacer(".", "_").Replace(ref.Name())
	return s.prefix + "-op-" + clean
}

// TenantSecretID returns the deterministic GCP Secret Manager secret ID used
// for a workspace-scoped tenant secret.
func (s *SecretSource) TenantSecretID(scope cloud.TenantScope, ref cloud.TenantSecretRef) string {
	clean := strings.NewReplacer(".", "_").Replace(ref.SecretID())
	return s.prefix + "-t-" + scope.Namespace() + "-" + clean
}

func (s *SecretSource) ResolveOperator(ctx context.Context, ref cloud.OperatorSecretRef) ([]byte, error) {
	if err := ctx.Err(); err != nil {
		return nil, err
	}
	if err := ref.Validate(); err != nil {
		return nil, err
	}
	b, err := s.client.AccessLatest(ctx, s.project, s.OperatorSecretID(ref))
	if err != nil {
		if errors.Is(err, cloud.ErrNotFound) {
			return nil, fmt.Errorf("%w: missing required operator secret %q", cloud.ErrNotFound, ref.Name())
		}
		return nil, cloud.ErrProvider
	}
	return b, nil
}

func (s *SecretSource) ResolveTenant(ctx context.Context, scope cloud.TenantScope, ref cloud.TenantSecretRef) ([]byte, error) {
	if err := ctx.Err(); err != nil {
		return nil, err
	}
	// Validate workspace ownership BEFORE calling Secret Manager.
	if err := ref.ValidateFor(scope); err != nil {
		return nil, err
	}
	b, err := s.client.AccessLatest(ctx, s.project, s.TenantSecretID(scope, ref))
	if err != nil {
		if errors.Is(err, cloud.ErrNotFound) {
			return nil, cloud.ErrNotFound
		}
		return nil, cloud.ErrProvider
	}
	return b, nil
}

type httpSecretManagerClient struct {
	httpClient *http.Client
	baseURL    string
}

func (c *httpSecretManagerClient) AccessLatest(ctx context.Context, project, secretID string) ([]byte, error) {
	u := fmt.Sprintf("%s/projects/%s/secrets/%s/versions/latest:access",
		c.baseURL, url.PathEscape(project), url.PathEscape(secretID))
	req, err := http.NewRequestWithContext(ctx, http.MethodGet, u, nil)
	if err != nil {
		return nil, cloud.ErrProvider
	}
	resp, err := c.httpClient.Do(req)
	if err != nil {
		return nil, cloud.ErrProvider
	}
	defer resp.Body.Close()
	if resp.StatusCode == http.StatusNotFound {
		return nil, cloud.ErrNotFound
	}
	if resp.StatusCode < 200 || resp.StatusCode >= 300 {
		return nil, cloud.ErrProvider
	}
	var doc struct {
		Payload struct {
			Data string `json:"data"`
		} `json:"payload"`
	}
	if err := json.NewDecoder(io.LimitReader(resp.Body, 256<<10)).Decode(&doc); err != nil {
		return nil, cloud.ErrProvider
	}
	return base64.StdEncoding.DecodeString(doc.Payload.Data)
}
