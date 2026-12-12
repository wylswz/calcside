package cloud_test

import (
	"context"
	"errors"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"calcside/internal/cloud"
	"calcside/internal/cloud/cloudtest"
)

func TestLocalSecretSourceConformance(t *testing.T) {
	cloudtest.RunSecretSourceConformance(t, func(t *testing.T, wsA cloud.TenantScope, tenantRef cloud.TenantSecretRef, tenantVal []byte, opRef cloud.OperatorSecretRef, opVal []byte) cloud.SecretSource {
		t.Helper()
		opDir := t.TempDir()
		tenDir := t.TempDir()
		if err := os.WriteFile(filepath.Join(opDir, opRef.Name()), append(append([]byte(nil), opVal...), '\n'), 0o600); err != nil {
			t.Fatal(err)
		}
		nsDir := filepath.Join(tenDir, wsA.Namespace())
		if err := os.MkdirAll(nsDir, 0o700); err != nil {
			t.Fatal(err)
		}
		if err := os.WriteFile(filepath.Join(nsDir, tenantRef.SecretID()), tenantVal, 0o600); err != nil {
			t.Fatal(err)
		}
		src, err := cloud.NewLocalSecretSource(cloud.LocalSecretSourceOptions{
			OperatorDir: opDir,
			TenantDir:   tenDir,
		})
		if err != nil {
			t.Fatal(err)
		}
		return src
	})
}

func TestLocalSecretSourceEnvFallbackAndRequireStartup(t *testing.T) {
	ctx := context.Background()
	opDir := t.TempDir()
	if err := os.WriteFile(filepath.Join(opDir, "db_dsn"), []byte("postgres://runtime\n"), 0o600); err != nil {
		t.Fatal(err)
	}
	env := map[string]string{
		"CALCSIDE_WORKER_SHARED_KEY": "env-worker-key",
	}
	src, err := cloud.NewLocalSecretSource(cloud.LocalSecretSourceOptions{
		OperatorDir: opDir,
		EnvPrefix:   "CALCSIDE_",
		EnvLookup: func(k string) (string, bool) {
			v, ok := env[k]
			return v, ok
		},
	})
	if err != nil {
		t.Fatal(err)
	}

	got, err := cloud.RequireOperatorSecrets(ctx, src, "db_dsn", "worker_shared_key")
	if err != nil {
		t.Fatalf("RequireOperatorSecrets: %v", err)
	}
	if string(got["db_dsn"]) != "postgres://runtime" || string(got["worker_shared_key"]) != "env-worker-key" {
		t.Fatalf("unexpected resolved values: %+v", got)
	}

	// Missing required secret fails startup and names the missing logical secret.
	_, err = cloud.RequireOperatorSecrets(ctx, src, "worker_shared_key", "secret_key")
	if !errors.Is(err, cloud.ErrNotFound) {
		t.Fatalf("expected ErrNotFound, got %v", err)
	}
	if !strings.Contains(err.Error(), "secret_key") {
		t.Fatalf("error should name missing logical secret: %v", err)
	}
	if strings.Contains(err.Error(), opDir) {
		t.Fatalf("error leaked host directory %q: %v", opDir, err)
	}

	// Tenant resolution never falls back to env vars even when EnvPrefix is set.
	ws, _ := cloud.NewTenantScope("ws_1")
	ref, _ := cloud.NewTenantSecretRef(ws, "worker_shared_key", "worker_shared_key")
	if _, err := src.ResolveTenant(ctx, ws, ref); !errors.Is(err, cloud.ErrNotFound) {
		t.Fatalf("tenant read leaked env operator secret: %v", err)
	}
}
