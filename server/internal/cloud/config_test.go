package cloud

import (
	"errors"
	"os"
	"path/filepath"
	"testing"
)

func TestProviderConfigValidation(t *testing.T) {
	t.Run("defaults_to_local", func(t *testing.T) {
		var cfg ProviderConfig
		if err := cfg.NormalizeAndValidate(); err != nil {
			t.Fatalf("unexpected error: %v", err)
		}
		if cfg.ObjectStoreProvider != ProviderLocal || cfg.KeyProvider != ProviderLocal || cfg.SecretSource != ProviderLocal {
			t.Fatalf("unexpected defaults: %+v", cfg)
		}
		if cfg.ObjectMaxBytes != DefaultObjectMaxBytes || cfg.ObjectMaxCount != DefaultObjectMaxCount {
			t.Fatalf("unexpected object limits: %+v", cfg)
		}
	})

	t.Run("rejects_unknown_providers", func(t *testing.T) {
		for _, tc := range []struct {
			name string
			cfg  ProviderConfig
		}{
			{"object_store", ProviderConfig{ObjectStoreProvider: "s3"}},
			{"key_provider", ProviderConfig{KeyProvider: "vault"}},
			{"secret_source", ProviderConfig{SecretSource: "azure"}},
		} {
			t.Run(tc.name, func(t *testing.T) {
				if err := tc.cfg.NormalizeAndValidate(); !errors.Is(err, ErrConfig) {
					t.Fatalf("expected ErrConfig, got %v", err)
				}
			})
		}
	})

	t.Run("rejects_inconsistent_gcp_configs", func(t *testing.T) {
		cases := []ProviderConfig{
			{ObjectStoreProvider: ProviderGCP},
			{ObjectStoreProvider: ProviderGCP, GCPBucket: "gs://my-bucket"},
			{KeyProvider: ProviderGCP},
			{KeyProvider: ProviderGCP, GCPKMSKeyName: "not-a-kms-key"},
			{SecretSource: ProviderGCP},
			{SecretSource: ProviderGCP, GCPProject: "BAD_PROJECT"},
		}
		for i, cfg := range cases {
			if err := cfg.NormalizeAndValidate(); !errors.Is(err, ErrConfig) {
				t.Fatalf("case %d: expected ErrConfig, got %v", i, err)
			}
		}
	})

	t.Run("accepts_valid_gcp_config_without_static_keys", func(t *testing.T) {
		t.Setenv("GOOGLE_APPLICATION_CREDENTIALS", "")
		t.Setenv("CALCSIDE_GCP_CREDENTIALS_JSON", "")
		t.Setenv("CALCSIDE_GCP_CREDENTIALS_FILE", "")
		cfg := ProviderConfig{
			ObjectStoreProvider: ProviderGCP,
			KeyProvider:         ProviderGCP,
			SecretSource:        ProviderGCP,
			GCPProject:          "calcside-prod-123",
			GCPBucket:           "calcside-runtime-objects",
			GCPKMSKeyName:       "projects/calcside-prod-123/locations/us-central1/keyRings/calcside/cryptoKeys/vault",
			GCPSecretPrefix:     "calcside",
		}
		if err := cfg.NormalizeAndValidate(); err != nil {
			t.Fatalf("valid GCP config rejected: %v", err)
		}
	})

	t.Run("rejects_static_credentials_fields_and_service_account_json", func(t *testing.T) {
		for _, cfg := range []ProviderConfig{
			{StaticCredentialsJSON: `{"type":"service_account"}`},
			{StaticCredentialsFile: "/tmp/sa.json"},
			{StaticAccessKey: "AKIA123456"},
		} {
			if err := cfg.NormalizeAndValidate(); !errors.Is(err, ErrConfig) {
				t.Fatalf("expected ErrConfig for static creds, got %v", err)
			}
		}

		saFile := filepath.Join(t.TempDir(), "sa.json")
		if err := os.WriteFile(saFile, []byte(`{"type":"service_account","private_key":"-----BEGIN PRIVATE KEY-----"}`), 0o600); err != nil {
			t.Fatal(err)
		}
		t.Setenv("GOOGLE_APPLICATION_CREDENTIALS", saFile)
		gcpCfg := ProviderConfig{
			ObjectStoreProvider: ProviderGCP,
			GCPBucket:           "calcside-runtime-objects",
		}
		if err := gcpCfg.NormalizeAndValidate(); !errors.Is(err, ErrConfig) {
			t.Fatalf("expected ErrConfig for service_account GOOGLE_APPLICATION_CREDENTIALS, got %v", err)
		}

		// Workload Identity Federation external_account config is permitted.
		wifFile := filepath.Join(t.TempDir(), "wif.json")
		if err := os.WriteFile(wifFile, []byte(`{"type":"external_account","audience":"//iam.googleapis.com/projects/1/locations/global/workloadIdentityPools/p/providers/k8s"}`), 0o600); err != nil {
			t.Fatal(err)
		}
		t.Setenv("GOOGLE_APPLICATION_CREDENTIALS", wifFile)
		if err := gcpCfg.NormalizeAndValidate(); err != nil {
			t.Fatalf("external_account WIF config unexpectedly rejected: %v", err)
		}
	})

	t.Run("rejects_traversal_and_overlapping_local_secret_dirs", func(t *testing.T) {
		cfg := ProviderConfig{LocalObjectDir: "/data/../escape"}
		if err := cfg.NormalizeAndValidate(); !errors.Is(err, ErrConfig) {
			t.Fatalf("expected ErrConfig for traversal, got %v", err)
		}
		overlap := ProviderConfig{
			LocalOperatorDir:     "/var/run/secrets/calcside",
			LocalTenantSecretDir: "/var/run/secrets/calcside/tenants",
		}
		if err := overlap.NormalizeAndValidate(); !errors.Is(err, ErrConfig) {
			t.Fatalf("expected ErrConfig for overlapping secret dirs, got %v", err)
		}
	})
}
