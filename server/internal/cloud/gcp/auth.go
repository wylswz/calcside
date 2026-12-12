// Package gcp implements Calcside's cloud.ObjectStore (Cloud Storage),
// cloud.KeyProvider (Cloud KMS envelope encryption), and cloud.SecretSource
// (Secret Manager) using Application Default Credentials / GKE Workload
// Identity. Long-lived static service account keys are rejected.
package gcp

import (
	"context"
	"encoding/json"
	"fmt"
	"net/http"
	"os"
	"strings"
	"time"

	"golang.org/x/oauth2"
	"golang.org/x/oauth2/google"

	"calcside/internal/cloud"
)

// RejectStaticCredentials verifies that no long-lived static cloud key is
// configured in the process environment. GKE Workload Identity metadata auth
// and Workload Identity Federation (external_account) remain allowed.
func RejectStaticCredentials(getenv func(string) string) error {
	if getenv == nil {
		getenv = os.Getenv
	}
	for _, k := range []string{
		"CALCSIDE_GCP_CREDENTIALS_JSON",
		"CALCSIDE_GCP_CREDENTIALS_FILE",
		"CALCSIDE_CLOUD_STATIC_KEY",
	} {
		if strings.TrimSpace(getenv(k)) != "" {
			return fmt.Errorf("%w: %s is forbidden; configure Workload Identity instead of static keys", cloud.ErrConfig, k)
		}
	}
	if path := strings.TrimSpace(getenv("GOOGLE_APPLICATION_CREDENTIALS")); path != "" {
		raw, err := os.ReadFile(path)
		if err != nil {
			return fmt.Errorf("%w: GOOGLE_APPLICATION_CREDENTIALS is unreadable; remove static keys and use Workload Identity", cloud.ErrConfig)
		}
		var doc struct {
			Type       string `json:"type"`
			PrivateKey string `json:"private_key"`
		}
		if err := json.Unmarshal(raw, &doc); err != nil {
			return fmt.Errorf("%w: GOOGLE_APPLICATION_CREDENTIALS is invalid; use Workload Identity", cloud.ErrConfig)
		}
		if doc.Type == "service_account" || doc.PrivateKey != "" {
			return fmt.Errorf("%w: static service_account keys are forbidden; configure Workload Identity instead", cloud.ErrConfig)
		}
	}
	return nil
}

// NewADCHTTPClient constructs an HTTP client authenticated via Application
// Default Credentials (GKE Workload Identity) after verifying no static key is
// configured.
func NewADCHTTPClient(ctx context.Context, scopes ...string) (*http.Client, error) {
	if err := RejectStaticCredentials(os.Getenv); err != nil {
		return nil, err
	}
	creds, err := google.FindDefaultCredentials(ctx, scopes...)
	if err != nil {
		return nil, fmt.Errorf("%w: workload identity / ADC unavailable", cloud.ErrConfig)
	}
	var quotaProject string
	if len(creds.JSON) > 0 {
		var meta struct {
			QuotaProjectID string `json:"quota_project_id"`
		}
		if json.Unmarshal(creds.JSON, &meta) == nil {
			quotaProject = strings.TrimSpace(meta.QuotaProjectID)
		}
	}
	base := &http.Transport{
		Proxy:                 http.ProxyFromEnvironment,
		MaxIdleConns:          32,
		IdleConnTimeout:       60 * time.Second,
		TLSHandshakeTimeout:   10 * time.Second,
		ResponseHeaderTimeout: 20 * time.Second,
	}
	var rt http.RoundTripper = &oauth2.Transport{
		Source: creds.TokenSource,
		Base:   base,
	}
	if quotaProject != "" {
		rt = &quotaProjectRoundTripper{base: rt, project: quotaProject}
	}
	return &http.Client{
		Transport: rt,
		Timeout:   30 * time.Second,
	}, nil
}

type quotaProjectRoundTripper struct {
	base    http.RoundTripper
	project string
}

func (q *quotaProjectRoundTripper) RoundTrip(req *http.Request) (*http.Response, error) {
	clone := req.Clone(req.Context())
	if clone.Header.Get("X-Goog-User-Project") == "" {
		clone.Header.Set("X-Goog-User-Project", q.project)
	}
	return q.base.RoundTrip(clone)
}
