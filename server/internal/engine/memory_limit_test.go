package engine

import (
	"context"
	"sync/atomic"
	"testing"
	"time"

	"calcside/internal/capability"
	capio "calcside/internal/capability/io"
	"calcside/internal/types"
)

func TestEngineMemoryLimitWatchdog(t *testing.T) {
	var fakeHeap atomic.Uint64
	e := New(4,
		WithMemoryLimit(64<<20),
		WithHeapSampler(func() uint64 { return fakeHeap.Load() }),
		WithWatchdogInterval(5*time.Millisecond),
	)
	defer e.Close()

	reg := capability.NewRegistry()
	reg.Register(capio.Factory())
	sess, err := NewSession(SessionDeps{Registry: reg}, SessionCreation{
		InstanceID:     "ins_mem",
		UserID:         "usr_1",
		MaxSteps:       10_000_000,
		MaxOutputBytes: 1 << 20,
	})
	if err != nil {
		t.Fatal(err)
	}
	defer sess.Close()

	// Under limit: normal execution succeeds.
	fakeHeap.Store(16 << 20)
	res := e.Exec(context.Background(), sess, "e1", "x = 1 + 2\nprint(x)", 2*time.Second, 100000, sess.Out.String)
	if res.Error != nil || res.Output != "3\n" {
		t.Fatalf("under limit failed: %+v", res)
	}

	// Over limit: watchdog cancels active exec and classifies it as memory_limit.
	fakeHeap.Store(128 << 20)
	res = e.Exec(context.Background(), sess, "e2", "def spin():\n  i = 0\n  while True:\n    i += 1\nspin()", 2*time.Second, 0, sess.Out.String)
	if res.Error == nil || res.Error.Type != types.ErrMemoryLimit {
		t.Fatalf("expected memory_limit error, got %+v", res)
	}
}
