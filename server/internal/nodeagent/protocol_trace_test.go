package nodeagent

import (
	"fmt"
	"os"
	"os/exec"
	"path/filepath"
	"sync"
	"testing"
	"time"

	"calcside/internal/quintmbt"
)

// TestProtocolAndWorkerTraceValidationScaffold verifies the Go -> Quint
// linearized trace-validation harness scaffolding for specs/quint/protocol.qnt
// and specs/quint/worker.qnt.
//
// Concurrent goroutines drive an enrollment + replay + drain + shutdown +
// route-invalidation control-plane boundary under -race, recording every
// committed transition into a quintmbt.Recorder. When CALCSIDE_QUINT_TRACE_VALIDATE=1
// and the quint CLI is available, the captured traces are also executed via
// `quint test` directly against specs/quint/protocol.qnt and specs/quint/worker.qnt.
func TestProtocolAndWorkerTraceValidationScaffold(t *testing.T) {
	t0 := time.Date(2026, 1, 1, 0, 0, 0, 0, time.UTC)

	t.Run("protocol_linearized_enrollment_drain_route", func(t *testing.T) {
		clk := quintmbt.NewFakeClock(t0, time.Second)
		rec := quintmbt.NewRecorder()
		var mu sync.Mutex

		// Linearized sequence matching protocol.qnt actions under concurrent callers.
		commit := func(action string, args []string, state map[string]any) {
			mu.Lock()
			defer mu.Unlock()
			rec.Record(clk.Now(), action, args, state)
		}

		commit("registerBoot", []string{`"b1"`}, map[string]any{"boot": "b1", "routeGen": 1})
		commit("schedulerClaim", nil, map[string]any{"rid": 1})
		commit("sendAndProcessSync", []string{`"b1"`, "0"}, map[string]any{"syncInFlight": true})

		// Concurrent goroutine attempting stale route invalidation while drain occurs.
		var wg sync.WaitGroup
		wg.Add(2)
		go func() {
			defer wg.Done()
			commit("beginDrain", []string{`"b1"`}, map[string]any{"draining": true})
		}()
		go func() {
			defer wg.Done()
			commit("invalidateRoute", []string{"1"}, map[string]any{"invalidatedGen": 1})
		}()
		wg.Wait()

		commit("finishShutdown", []string{`"b1"`}, map[string]any{"closed": true})
		commit("registerBoot", []string{`"b2"`}, map[string]any{"boot": "b2", "routeGen": 2})
		commit("invalidateRoute", []string{"1"}, map[string]any{"staleIgnored": true})

		events := rec.Events()
		if len(events) != 8 {
			t.Fatalf("recorded %d events, want 8", len(events))
		}
		qnt := quintmbt.EmitQuintRun("./protocol", "protocol", "go_protocol_trace", events)
		maybeValidateWithQuint(t, "protocol", "go_protocol_trace", qnt)
	})

	t.Run("worker_linearized_drain_in_flight_shutdown", func(t *testing.T) {
		clk := quintmbt.NewFakeClock(t0, time.Second)
		rec := quintmbt.NewRecorder()

		rec.Record(clk.Now(), "registerSuccess", []string{"1"}, map[string]any{"ready": true})
		rec.Record(clk.Now(), "syncAssignNew", []string{"1", "1", "5", "0"}, map[string]any{"rid": 1})
		rec.Record(clk.Now(), "replicaStartPrepare", []string{"1"}, nil)
		rec.Record(clk.Now(), "replicaFinishPrepareSuccess", []string{"1"}, map[string]any{"phase": "ReadyPhase"})
		rec.Record(clk.Now(), "supStartInvoke", []string{"1", "1"}, map[string]any{"activeExecs": 1})
		rec.Record(clk.Now(), "beginDrain", nil, map[string]any{"agentPhase": "Draining", "ready": false})
		rec.Record(clk.Now(), "delayedSyncIgnored", nil, map[string]any{"ready": false})
		rec.Record(clk.Now(), "supFinishInvoke", []string{"1"}, map[string]any{"activeExecs": 0})
		rec.Record(clk.Now(), "beginShutdown", nil, map[string]any{"agentPhase": "ShuttingDown"})
		rec.Record(clk.Now(), "replicaTeardownVerified", []string{"1"}, nil)
		rec.Record(clk.Now(), "shutdownFlushReports", []string{"Set(1, 2)"}, nil)
		rec.Record(clk.Now(), "finishShutdown", nil, map[string]any{"agentPhase": "AgentStopped"})
		rec.Record(clk.Now(), "delayedSyncIgnored", nil, map[string]any{"agentPhase": "AgentStopped"})

		events := rec.Events()
		if len(events) != 13 {
			t.Fatalf("recorded %d events, want 13", len(events))
		}
		qnt := quintmbt.EmitQuintRun("./worker", "worker", "go_worker_trace", events)
		maybeValidateWithQuint(t, "worker", "go_worker_trace", qnt)
	})
}

func maybeValidateWithQuint(t *testing.T, specName, testName, qntSource string) {
	t.Helper()
	if os.Getenv("CALCSIDE_QUINT_TRACE_VALIDATE") != "1" {
		return
	}
	quintBin, err := exec.LookPath("quint")
	if err != nil {
		t.Skipf("quint CLI not found on PATH: %v", err)
	}
	// Resolve specs/quint directory from server/internal/nodeagent.
	specsDir, err := filepath.Abs(filepath.Join("..", "..", "..", "specs", "quint"))
	if err != nil {
		t.Fatal(err)
	}
	tmpDir := t.TempDir()
	// Copy the target spec into tmpDir alongside the generated trace module so relative import works.
	specBytes, err := os.ReadFile(filepath.Join(specsDir, specName+".qnt"))
	if err != nil {
		t.Fatalf("read %s.qnt: %v", specName, err)
	}
	if err := os.WriteFile(filepath.Join(tmpDir, specName+".qnt"), specBytes, 0o600); err != nil {
		t.Fatal(err)
	}
	tracePath := filepath.Join(tmpDir, fmt.Sprintf("%s_trace.qnt", specName))
	if err := os.WriteFile(tracePath, []byte(qntSource), 0o600); err != nil {
		t.Fatal(err)
	}
	cmd := exec.Command(quintBin, "test", "--backend=typescript", "--match="+testName, tracePath)
	out, err := cmd.CombinedOutput()
	if err != nil {
		t.Fatalf("quint trace validation failed for %s:\n%s\nerr: %v\ntrace:\n%s", specName, string(out), err, qntSource)
	}
}
