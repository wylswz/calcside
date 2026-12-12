package quintmbt

import (
	"strings"
	"sync"
	"testing"
	"time"
)

func TestFakeClock(t *testing.T) {
	t0 := time.Date(2026, 1, 1, 0, 0, 0, 0, time.UTC)
	clk := NewFakeClock(t0, time.Second)
	if !clk.Now().Equal(t0) {
		t.Fatalf("initial Now = %v, want %v", clk.Now(), t0)
	}
	if got := clk.Tick(); !got.Equal(t0.Add(time.Second)) {
		t.Fatalf("after Tick = %v, want +1s", got)
	}
	if got := clk.Advance(4 * time.Second); !got.Equal(t0.Add(5 * time.Second)) {
		t.Fatalf("after Advance = %v, want +5s", got)
	}
}

func TestIDMap(t *testing.T) {
	m := NewIDMap[string, string]()
	if err := m.Bind("i1", "pin_abc"); err != nil {
		t.Fatalf("Bind: %v", err)
	}
	// Idempotent re-bind succeeds.
	if err := m.Bind("i1", "pin_abc"); err != nil {
		t.Fatalf("idempotent Bind: %v", err)
	}
	// Conflicting forward or reverse bind fails.
	if err := m.Bind("i1", "pin_other"); err == nil {
		t.Fatal("expected error on conflicting forward bind")
	}
	if err := m.Bind("i2", "pin_abc"); err == nil {
		t.Fatal("expected error on conflicting reverse bind")
	}
	c, ok := m.Concrete("i1")
	if !ok || c != "pin_abc" {
		t.Fatalf("Concrete(i1) = (%q, %v)", c, ok)
	}
	a, ok := m.Abstract("pin_abc")
	if !ok || a != "i1" {
		t.Fatalf("Abstract(pin_abc) = (%q, %v)", a, ok)
	}
}

func TestRecorderLinearizedAndEmitQuintRun(t *testing.T) {
	t0 := time.Date(2026, 1, 1, 0, 0, 0, 0, time.UTC)
	rec := NewRecorder()
	var wg sync.WaitGroup
	for i := 0; i < 8; i++ {
		wg.Add(1)
		go func() {
			defer wg.Done()
			rec.Record(t0, "tick", nil, map[string]any{"ok": true})
		}()
	}
	wg.Wait()
	evs := rec.Events()
	if len(evs) != 8 {
		t.Fatalf("recorded %d events, want 8", len(evs))
	}
	for i, ev := range evs {
		if ev.Seq != int64(i+1) {
			t.Fatalf("event %d seq = %d, want %d", i, ev.Seq, i+1)
		}
	}

	qnt := EmitQuintRun("./protocol", "protocol", "recordedRun", []Event{
		{Action: "registerBoot", Args: []string{`"b1"`}},
		{Action: "beginDrain", Args: []string{`"b1"`}},
		{Action: "finishShutdown", Args: []string{`"b1"`}},
	})
	for _, want := range []string{
		`import protocol.* from "./protocol"`,
		`.then(registerBoot("b1"))`,
		`.then(beginDrain("b1"))`,
		`.then(finishShutdown("b1"))`,
		`.expect(invAll)`,
	} {
		if !strings.Contains(qnt, want) {
			t.Fatalf("EmitQuintRun missing %q:\n%s", want, qnt)
		}
	}
}
