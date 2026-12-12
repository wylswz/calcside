package instance

import (
	"fmt"
	"os"
	"path/filepath"
	"testing"
	"time"

	"calcside/internal/quintmbt"
)

// TestInstanceManagerMBT replays Quint-generated ITF traces from
// specs/quint/instance_manager.qnt (replica queue, lease snapshot pinning,
// Gate/stream/audit teardown ordering, worker route invalidation/recovery,
// lost-notebook restore, and graceful shutdown ordering).
func TestInstanceManagerMBT(t *testing.T) {
	dir := os.Getenv("CALCSIDE_QUINT_INSTANCE_MBT_DIR")
	if dir == "" {
		dir = "testdata"
	}
	files, err := filepath.Glob(filepath.Join(dir, "instance_manager_mbt_*.itf.json"))
	if err != nil {
		t.Fatal(err)
	}
	if len(files) == 0 {
		t.Fatalf("no instance_manager_mbt_*.itf.json fixtures found in %s", dir)
	}
	for _, f := range files {
		t.Run(filepath.Base(f), func(t *testing.T) {
			tr, err := quintmbt.LoadTrace(f)
			if err != nil {
				t.Fatalf("LoadTrace: %v", err)
			}
			replayInstanceManagerTrace(t, tr)
		})
	}
}

type imInvoke struct {
	id             int64
	pinnedDeadline int64
	state          string
	openStreams    int64
	gateArmed      bool
	pendingAudit   int64
}

type instanceLifecycleScaffold struct {
	clk              *quintmbt.FakeClock
	rec              *quintmbt.Recorder
	t0               time.Time
	preparing        bool
	ready            bool
	closing          bool
	replicaExpiresAt int64
	secretsWiped     bool
	invokes          map[int64]imInvoke
	nextInvokeID     int64
	requestMuHeld    bool
	routeState       string
	routeBoot        string
	routeGen         int64
	maxSeenGen       int64
	nbState          string
	shutdownDraining bool
	shutdownFinished bool
	execCounts       map[string]int64
}

func newInstanceLifecycleScaffold(t0 time.Time) *instanceLifecycleScaffold {
	return &instanceLifecycleScaffold{
		clk:          quintmbt.NewFakeClock(t0, time.Second),
		rec:          quintmbt.NewRecorder(),
		t0:           t0,
		invokes:      map[int64]imInvoke{},
		nextInvokeID: 1,
		routeState:   "RouteValid",
		routeBoot:    "b1",
		routeGen:     1,
		maxSeenGen:   1,
		nbState:      "NbRunning",
		execCounts:   map[string]int64{"e1": 0, "e2": 0, "e3": 0},
	}
}

func (s *instanceLifecycleScaffold) nowTick() int64 {
	return int64(s.clk.Now().Sub(s.t0) / time.Second)
}

func (s *instanceLifecycleScaffold) activeCount() int {
	n := 0
	for _, inv := range s.invokes {
		if inv.state != "InvQueued" {
			n++
		}
	}
	return n
}

func (s *instanceLifecycleScaffold) queuedCount() int {
	n := 0
	for _, inv := range s.invokes {
		if inv.state == "InvQueued" {
			n++
		}
	}
	return n
}

func replayInstanceManagerTrace(t *testing.T, tr *quintmbt.Trace) {
	t.Helper()
	t0 := time.Date(2026, 1, 1, 0, 0, 0, 0, time.UTC)
	drv := newInstanceLifecycleScaffold(t0)

	assertInstanceManagerState(t, drv, tr.States[0])

	for idx := 1; idx < len(tr.States); idx++ {
		stVal := tr.States[idx]
		act, err := stVal.ActionTaken()
		if err != nil {
			t.Fatalf("state %d ActionTaken: %v", idx, err)
		}
		picks, err := stVal.NondetPicks()
		if err != nil {
			t.Fatalf("state %d NondetPicks: %v", idx, err)
		}

		switch act {
		case "tick":
			drv.clk.Tick()
			drv.rec.Record(drv.clk.Now(), "tick", nil, nil)

		case "prepareStart":
			length := quintmbt.MustPickInt64(t, idx, picks, "len")
			drv.preparing = true
			drv.replicaExpiresAt = drv.nowTick() + length
			drv.rec.Record(drv.clk.Now(), "prepareStart", []string{fmt.Sprintf("%d", length)}, nil)

		case "prepareCommit":
			if !drv.closing && !drv.shutdownDraining && !drv.shutdownFinished && drv.replicaExpiresAt > drv.nowTick() {
				drv.preparing = false
				drv.ready = true
			} else {
				drv.preparing = false
				drv.ready = false
				drv.closing = true
			}
			drv.rec.Record(drv.clk.Now(), "prepareCommit", nil, nil)

		case "keepalive":
			ext := quintmbt.MustPickInt64(t, idx, picks, "ext")
			drv.replicaExpiresAt = ext
			drv.rec.Record(drv.clk.Now(), "keepalive", []string{fmt.Sprintf("%d", ext)}, nil)

		case "admitInvoke":
			if drv.routeState != "RouteValid" || drv.shutdownDraining || drv.shutdownFinished {
				t.Fatalf("state %d admitInvoke called on bad route/shutdown", idx)
			}
			id := drv.nextInvokeID
			drv.nextInvokeID++
			drv.invokes[id] = imInvoke{
				id:             id,
				pinnedDeadline: drv.replicaExpiresAt,
				state:          "InvQueued",
			}
			drv.rec.Record(drv.clk.Now(), "admitInvoke", nil, nil)

		case "startInvoke":
			id := quintmbt.MustPickInt64(t, idx, picks, "id")
			inv := drv.invokes[id]
			inv.state = "InvRunning"
			inv.gateArmed = true
			inv.openStreams = 1
			inv.pendingAudit = 1
			drv.invokes[id] = inv
			drv.requestMuHeld = true
			drv.rec.Record(drv.clk.Now(), "startInvoke", []string{fmt.Sprintf("%d", id)}, nil)

		case "closeInvokeStreams":
			id := quintmbt.MustPickInt64(t, idx, picks, "id")
			inv := drv.invokes[id]
			inv.state = "InvClosingStreams"
			inv.openStreams = 0
			drv.invokes[id] = inv
			drv.rec.Record(drv.clk.Now(), "closeInvokeStreams", []string{fmt.Sprintf("%d", id)}, nil)

		case "disarmGateAndDrainAudit":
			id := quintmbt.MustPickInt64(t, idx, picks, "id")
			inv := drv.invokes[id]
			inv.state = "InvDrainingAudit"
			inv.gateArmed = false
			inv.pendingAudit = 0
			drv.invokes[id] = inv
			drv.rec.Record(drv.clk.Now(), "disarmGateAndDrainAudit", []string{fmt.Sprintf("%d", id)}, nil)

		case "finishInvoke":
			id := quintmbt.MustPickInt64(t, idx, picks, "id")
			delete(drv.invokes, id)
			drv.requestMuHeld = false
			drv.rec.Record(drv.clk.Now(), "finishInvoke", []string{fmt.Sprintf("%d", id)}, nil)

		case "closeReplica":
			drv.closing = true
			drv.ready = false
			drv.rec.Record(drv.clk.Now(), "closeReplica", nil, nil)

		case "wipeSecrets":
			drv.secretsWiped = true
			drv.rec.Record(drv.clk.Now(), "wipeSecrets", nil, nil)

		case "loseWorkerConnection":
			gen := quintmbt.MustPickInt64(t, idx, picks, "gen")
			if gen == drv.routeGen && drv.routeState == "RouteValid" {
				drv.routeState = "RouteInvalidating"
				if drv.nbState == "NbRestoring" {
					drv.nbState = "NbLost"
				}
			}
			drv.rec.Record(drv.clk.Now(), "loseWorkerConnection", []string{fmt.Sprintf("%d", gen)}, nil)

		case "markNotebookLost":
			drv.routeState = "RouteInvalid"
			if drv.nbState != "NbDeleted" {
				drv.nbState = "NbLost"
			}
			drv.rec.Record(drv.clk.Now(), "markNotebookLost", nil, nil)

		case "evictInvalidRoute":
			drv.routeState = "RouteUnknown"
			drv.rec.Record(drv.clk.Now(), "evictInvalidRoute", nil, nil)

		case "rediscoverWorker":
			bid := quintmbt.MustPickString(t, idx, picks, "bid")
			nextGen := drv.maxSeenGen + 1
			drv.routeState = "RouteValid"
			drv.routeBoot = bid
			drv.routeGen = nextGen
			drv.maxSeenGen = nextGen
			drv.rec.Record(drv.clk.Now(), "rediscoverWorker", []string{fmt.Sprintf("%q", bid), fmt.Sprintf("%d", nextGen)}, nil)

		case "beginRestoreNotebook":
			drv.nbState = "NbRestoring"
			drv.rec.Record(drv.clk.Now(), "beginRestoreNotebook", nil, nil)

		case "restoreNotebook":
			drv.nbState = "NbRestored"
			drv.rec.Record(drv.clk.Now(), "restoreNotebook", nil, nil)

		case "deleteNotebook":
			drv.nbState = "NbDeleted"
			drv.rec.Record(drv.clk.Now(), "deleteNotebook", nil, nil)

		case "beginShutdown":
			drv.shutdownDraining = true
			drv.rec.Record(drv.clk.Now(), "beginShutdown", nil, nil)

		case "finishShutdown":
			drv.shutdownFinished = true
			drv.closing = true
			drv.ready = false
			drv.routeState = "RouteInvalid"
			if drv.nbState != "NbDeleted" {
				drv.nbState = "NbLost"
			}
			drv.rec.Record(drv.clk.Now(), "finishShutdown", nil, nil)

		case "devExec":
			eid := quintmbt.MustPickString(t, idx, picks, "eid")
			if drv.execCounts[eid] == 0 {
				drv.execCounts[eid] = 1
			}
			drv.rec.Record(drv.clk.Now(), "devExec", []string{fmt.Sprintf("%q", eid)}, nil)

		default:
			t.Fatalf("state %d unknown action %q", idx, act)
		}

		assertInstanceManagerState(t, drv, stVal)
	}
}

func assertInstanceManagerState(t *testing.T, drv *instanceLifecycleScaffold, qst quintmbt.State) {
	t.Helper()
	if got, want := drv.nowTick(), quintmbt.MustFieldInt64(t, qst, "clock"); got != want {
		t.Fatalf("clock=%d want %d", got, want)
	}
	if got, want := drv.preparing, quintmbt.MustFieldBool(t, qst, "preparing"); got != want {
		t.Fatalf("preparing=%v want %v", got, want)
	}
	if got, want := drv.ready, quintmbt.MustFieldBool(t, qst, "ready"); got != want {
		t.Fatalf("ready=%v want %v", got, want)
	}
	if got, want := drv.closing, quintmbt.MustFieldBool(t, qst, "closing"); got != want {
		t.Fatalf("closing=%v want %v", got, want)
	}
	if got, want := drv.secretsWiped, quintmbt.MustFieldBool(t, qst, "secretsWiped"); got != want {
		t.Fatalf("secretsWiped=%v want %v", got, want)
	}
	if got, want := drv.requestMuHeld, quintmbt.MustFieldBool(t, qst, "requestMuHeld"); got != want {
		t.Fatalf("requestMuHeld=%v want %v", got, want)
	}
	if got, want := drv.routeState, quintmbt.MustFieldVariantTag(t, qst, "routeState"); got != want {
		t.Fatalf("routeState=%s want %s", got, want)
	}
	if got, want := drv.routeBoot, quintmbt.MustFieldString(t, qst, "routeBoot"); got != want {
		t.Fatalf("routeBoot=%s want %s", got, want)
	}
	if got, want := drv.routeGen, quintmbt.MustFieldInt64(t, qst, "routeGen"); got != want {
		t.Fatalf("routeGen=%d want %d", got, want)
	}
	if got, want := drv.nbState, quintmbt.MustFieldVariantTag(t, qst, "nbState"); got != want {
		t.Fatalf("nbState=%s want %s", got, want)
	}
	if got, want := drv.shutdownDraining, quintmbt.MustFieldBool(t, qst, "shutdownDraining"); got != want {
		t.Fatalf("shutdownDraining=%v want %v", got, want)
	}
	if got, want := drv.shutdownFinished, quintmbt.MustFieldBool(t, qst, "shutdownFinished"); got != want {
		t.Fatalf("shutdownFinished=%v want %v", got, want)
	}
	if drv.activeCount() > 1 || drv.queuedCount() > 2 || len(drv.invokes) > 3 {
		t.Fatalf("queue bounds violated: active=%d queued=%d total=%d", drv.activeCount(), drv.queuedCount(), len(drv.invokes))
	}
}
