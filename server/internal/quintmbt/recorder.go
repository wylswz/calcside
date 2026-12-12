package quintmbt

import (
	"fmt"
	"strings"
	"sync"
	"time"
)

// Event is one linearized transition captured from a Go execution for
// Go -> Quint trace validation.
type Event struct {
	Seq       int64
	Timestamp time.Time
	Action    string
	Args      []string
	PostState map[string]any
}

// Recorder captures committed Go actions in strict linearizable order so
// concurrent Go tests (e.g. worker registration, sync, drain, route recovery)
// can validate their execution traces against Quint specifications.
type Recorder struct {
	mu     sync.Mutex
	seq    int64
	events []Event
}

// NewRecorder creates an empty linearized event recorder.
func NewRecorder() *Recorder {
	return &Recorder{}
}

// Record appends one committed action with optional Quint-formatted argument
// expressions and a shallow copy of the post-state snapshot.
func (r *Recorder) Record(ts time.Time, action string, args []string, postState map[string]any) Event {
	r.mu.Lock()
	defer r.mu.Unlock()
	r.seq++
	copiedArgs := append([]string(nil), args...)
	var copiedState map[string]any
	if len(postState) > 0 {
		copiedState = make(map[string]any, len(postState))
		for k, v := range postState {
			copiedState[k] = v
		}
	}
	ev := Event{
		Seq:       r.seq,
		Timestamp: ts.UTC(),
		Action:    action,
		Args:      copiedArgs,
		PostState: copiedState,
	}
	r.events = append(r.events, ev)
	return ev
}

// Events returns a copy of all recorded events in linearized sequence order.
func (r *Recorder) Events() []Event {
	r.mu.Lock()
	defer r.mu.Unlock()
	out := make([]Event, len(r.events))
	copy(out, r.events)
	return out
}

// EmitQuintRun renders a captured event sequence into an executable Quint
// `run` validation module that imports moduleName, replays every action with
// `.then(...)`, and checks `.expect(invAll)` after each step.
func EmitQuintRun(specImportPath, moduleName, testName string, events []Event) string {
	var b strings.Builder
	fmt.Fprintf(&b, "module %s_trace {\n", testName)
	fmt.Fprintf(&b, "  import %s.* from %q\n\n", moduleName, specImportPath)
	fmt.Fprintf(&b, "  run %s = {\n", testName)
	b.WriteString("    init\n")
	for _, ev := range events {
		if len(ev.Args) == 0 {
			fmt.Fprintf(&b, "      .then(%s)\n", ev.Action)
		} else {
			fmt.Fprintf(&b, "      .then(%s(%s))\n", ev.Action, strings.Join(ev.Args, ", "))
		}
		b.WriteString("      .expect(invAll)\n")
	}
	b.WriteString("  }\n")
	b.WriteString("}\n")
	return b.String()
}
