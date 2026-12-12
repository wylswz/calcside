package gcp

import (
	"context"
	"errors"
	"net/http"
	"os"
	"os/exec"
	"strings"
	"testing"
	"time"

	"golang.org/x/oauth2"

	"calcside/internal/cloud"
	"calcside/internal/cloud/cloudtest"
)

func liveTestHTTPClient(t *testing.T, project string) *http.Client {
	t.Helper()
	ctx, cancel := context.WithTimeout(context.Background(), 20*time.Second)
	defer cancel()

	if os.Getenv("CALCSIDE_TEST_GCP_USE_GCLOUD_TOKEN") != "1" {
		hc, err := NewADCHTTPClient(ctx, "https://www.googleapis.com/auth/cloud-platform")
		if err == nil {
			return hc
		}
		t.Fatalf("ADC unavailable (%v); configure ADC or set CALCSIDE_TEST_GCP_USE_GCLOUD_TOKEN=1", err)
	}

	cmd := exec.CommandContext(ctx, "gcloud", "auth", "print-access-token", "--quiet")
	cmd.Env = append(os.Environ(), `CLOUDSDK_METRICS_REQUEST_ATTRIBUTION=agent-skills/1.0 (skill:gcloud; plugin:google-cloud-developer)`)
	out, err := cmd.Output()
	if err != nil {
		t.Fatalf("gcloud auth print-access-token failed: %v", err)
	}
	tok := strings.TrimSpace(string(out))
	if tok == "" {
		t.Fatal("gcloud returned empty access token")
	}
	base := &http.Transport{
		Proxy:                 http.ProxyFromEnvironment,
		MaxIdleConns:          16,
		IdleConnTimeout:       60 * time.Second,
		TLSHandshakeTimeout:   10 * time.Second,
		ResponseHeaderTimeout: 20 * time.Second,
	}
	rt := &quotaProjectRoundTripper{
		project: project,
		base: &oauth2.Transport{
			Source: oauth2.StaticTokenSource(&oauth2.Token{AccessToken: tok}),
			Base:   base,
		},
	}
	return &http.Client{Transport: rt, Timeout: 30 * time.Second}
}

// TestLiveGCPProviders runs live integration & conformance checks against real
// Google Cloud Storage, Cloud KMS, and Secret Manager APIs when explicitly
// opted in via CALCSIDE_TEST_GCP_PROJECT.
func TestLiveGCPProviders(t *testing.T) {
	project := strings.TrimSpace(os.Getenv("CALCSIDE_TEST_GCP_PROJECT"))
	if project == "" {
		t.Skip("set CALCSIDE_TEST_GCP_PROJECT to run live GCP integration tests")
	}
	bucket := strings.TrimSpace(os.Getenv("CALCSIDE_TEST_GCP_BUCKET"))
	kmsKey := strings.TrimSpace(os.Getenv("CALCSIDE_TEST_GCP_KMS_KEY"))
	secretPrefix := strings.TrimSpace(os.Getenv("CALCSIDE_TEST_GCP_SECRET_PREFIX"))

	hc := liveTestHTTPClient(t, project)
	ctx := context.Background()

	if bucket != "" {
		t.Run("gcs_object_store", func(t *testing.T) {
			gcsClient := &httpGCSClient{
				httpClient: hc,
				baseURL:    "https://storage.googleapis.com",
			}
			// Verify bucket health check directly.
			if err := gcsClient.CheckBucket(ctx, bucket); err != nil {
				t.Fatalf("CheckBucket(%q): %v", bucket, err)
			}
			// Run the full provider-neutral ObjectStore conformance suite against real GCS.
			cloudtest.RunObjectStoreConformance(t, func(t *testing.T, clk *cloudtest.ClockController, maxBytes int64, maxCount int) cloud.ObjectStore {
				t.Helper()
				st, err := NewObjectStore(ctx, ObjectStoreOptions{
					Bucket:   bucket,
					MaxBytes: maxBytes,
					MaxCount: maxCount,
					Now:      clk.Current,
					Client:   gcsClient,
				})
				if err != nil {
					t.Fatalf("NewObjectStore: %v", err)
				}
				return st
			})
		})
	}

	if kmsKey != "" {
		t.Run("cloud_kms_key_provider", func(t *testing.T) {
			kmsClient := &httpKMSClient{
				httpClient: hc,
				baseURL:    "https://cloudkms.googleapis.com/v1",
			}
			kp, err := NewKMSKeyProvider(ctx, KMSKeyProviderOptions{
				KeyName: kmsKey,
				Client:  kmsClient,
			})
			if err != nil {
				t.Fatalf("NewKMSKeyProvider: %v", err)
			}
			keyID, err := kp.ActiveKeyID(ctx)
			if err != nil || keyID == "" {
				t.Fatalf("ActiveKeyID: id=%q err=%v", keyID, err)
			}
			// Run full provider-neutral KeyProvider conformance suite against real Cloud KMS.
			cloudtest.RunKeyProviderConformance(t, func(t *testing.T) cloud.KeyProvider {
				t.Helper()
				return kp
			})
		})
	}

	if secretPrefix != "" {
		t.Run("secret_manager_source", func(t *testing.T) {
			smClient := &httpSecretManagerClient{
				httpClient: hc,
				baseURL:    "https://secretmanager.googleapis.com/v1",
			}
			ss, err := NewSecretSource(ctx, SecretSourceOptions{
				Project: project,
				Prefix:  secretPrefix,
				Client:  smClient,
			})
			if err != nil {
				t.Fatalf("NewSecretSource: %v", err)
			}

			opRef, err := cloud.NewOperatorSecretRef("worker.shared_key")
			if err != nil {
				t.Fatal(err)
			}
			gotOp, err := ss.ResolveOperator(ctx, opRef)
			if err != nil {
				t.Fatalf("ResolveOperator: %v", err)
			}
			wantOp := os.Getenv("CALCSIDE_TEST_GCP_OP_SECRET_VALUE")
			if wantOp == "" {
				wantOp = "live-worker-shared-key-test-value-20261211"
			}
			if string(gotOp) != wantOp {
				t.Fatalf("unexpected operator secret value length=%d", len(gotOp))
			}

			wsName := strings.TrimSpace(os.Getenv("CALCSIDE_TEST_GCP_WORKSPACE_ID"))
			if wsName == "" {
				wsName = "ws_live_a"
			}
			secID := strings.TrimSpace(os.Getenv("CALCSIDE_TEST_GCP_SECRET_ID"))
			if secID == "" {
				secID = "sec_live_1"
			}
			wsA, err := cloud.NewTenantScope(wsName)
			if err != nil {
				t.Fatal(err)
			}
			wsB, err := cloud.NewTenantScope(wsName + "_other")
			if err != nil {
				t.Fatal(err)
			}
			tRef, err := cloud.NewTenantSecretRef(wsA, secID, "LIVE_SECRET")
			if err != nil {
				t.Fatal(err)
			}
			gotTenant, err := ss.ResolveTenant(ctx, wsA, tRef)
			if err != nil {
				t.Fatalf("ResolveTenant(%s): %v", wsName, err)
			}
			wantTenant := os.Getenv("CALCSIDE_TEST_GCP_TENANT_SECRET_VALUE")
			if wantTenant == "" {
				wantTenant = "live-tenant-secret-test-value-20261211"
			}
			if string(gotTenant) != wantTenant {
				t.Fatalf("unexpected tenant secret value length=%d", len(gotTenant))
			}

			// Cross-tenant resolution must be rejected locally with ErrCrossTenant.
			if _, err := ss.ResolveTenant(ctx, wsB, tRef); !errors.Is(err, cloud.ErrCrossTenant) {
				t.Fatalf("cross-tenant ResolveTenant: got %v want ErrCrossTenant", err)
			}

			// Missing operator secret returns ErrNotFound.
			missingRef, err := cloud.NewOperatorSecretRef("missing.secret")
			if err != nil {
				t.Fatal(err)
			}
			if _, err := ss.ResolveOperator(ctx, missingRef); !errors.Is(err, cloud.ErrNotFound) {
				t.Fatalf("missing ResolveOperator: got %v want ErrNotFound", err)
			}
		})
	}
}
