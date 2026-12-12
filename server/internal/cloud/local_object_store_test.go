package cloud_test

import (
	"context"
	"errors"
	"os"
	"strings"
	"testing"
	"time"

	"calcside/internal/cloud"
	"calcside/internal/cloud/cloudtest"
)

func TestLocalObjectStoreConformance(t *testing.T) {
	cloudtest.RunObjectStoreConformance(t, func(t *testing.T, clk *cloudtest.ClockController, maxBytes int64, maxCount int) cloud.ObjectStore {
		t.Helper()
		st, err := cloud.NewLocalObjectStore(cloud.LocalObjectStoreOptions{
			Dir:      t.TempDir(),
			MaxBytes: maxBytes,
			MaxCount: maxCount,
			Now:      clk.Current,
		})
		if err != nil {
			t.Fatal(err)
		}
		return st
	})
}

func TestLocalObjectStoreCheckSweepAndSanitizedErrors(t *testing.T) {
	dir := t.TempDir()
	now := time.Date(2026, 6, 1, 12, 0, 0, 0, time.UTC)
	st, err := cloud.NewLocalObjectStore(cloud.LocalObjectStoreOptions{
		Dir: dir,
		Now: func() time.Time { return now },
	})
	if err != nil {
		t.Fatal(err)
	}
	if err := st.Check(context.Background()); err != nil {
		t.Fatalf("Check: %v", err)
	}
	ws, _ := cloud.NewTenantScope("ws_sweep")
	ref, err := st.Put(context.Background(), ws, cloud.ObjectKindPreview, []byte("hi"), cloud.PutOptions{TTL: time.Minute})
	if err != nil {
		t.Fatal(err)
	}
	now = now.Add(2 * time.Minute)
	removed, err := st.SweepExpired(context.Background())
	if err != nil || removed != 1 {
		t.Fatalf("SweepExpired: removed=%d err=%v", removed, err)
	}
	if _, _, err := st.Get(context.Background(), ws, ref); !errors.Is(err, cloud.ErrNotFound) {
		t.Fatalf("Get after sweep: %v", err)
	}

	// Simulate backend filesystem failure: remove root dir and verify Check
	// returns ErrProvider without leaking the host path.
	if err := os.RemoveAll(dir); err != nil {
		t.Fatal(err)
	}
	err = st.Check(context.Background())
	if !errors.Is(err, cloud.ErrProvider) {
		t.Fatalf("Check on removed dir: got %v want ErrProvider", err)
	}
	if strings.Contains(err.Error(), dir) {
		t.Fatalf("provider error leaked host path %q: %v", dir, err)
	}
}
