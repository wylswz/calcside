// Package engine runs Starlark code against an instance's capability
// bindings: it serializes execs per instance, enforces step/time/output
// limits, persists mutable globals across execs (REPL chunk semantics),
// classifies errors, and runs a heap watchdog that cancels execs when
// process memory exceeds the configured limit.
package engine

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"log/slog"
	"maps"
	"runtime"
	"runtime/metrics"
	"slices"
	"sort"
	"strings"
	"sync"
	"time"

	"go.starlark.net/resolve"
	"go.starlark.net/starlark"
	"go.starlark.net/starlarkstruct"
	"go.starlark.net/syntax"

	"calcside/internal/capability"
	capinterrupt "calcside/internal/capability/interrupt"
	capio "calcside/internal/capability/io"
	"calcside/internal/module"
	"calcside/internal/secrets"
	"calcside/internal/stdlib"
	"calcside/internal/stream"
	"calcside/internal/types"
)

// Session is the per-instance runtime state shared by all execs.
type Session struct {
	Gate        *capability.Gate
	Predeclared starlark.StringDict // capabilities + json + math + print
	Globals     starlark.StringDict // user globals, persisted across execs (mutable)
	ExecMu      sync.Mutex          // serializes execs on this instance

	InstanceID string
	UserID     string
	UserEmail  string
	Labels     map[string]string

	// Out captures print/io output; the caller resets it per exec.
	Out *capio.Buffer
	// Displays collects io.display chart specs; the caller resets it
	// per exec and drains it into the result. Nil-safe.
	Displays *capio.Displays
	// Capabilities are the granted typed configs, including implicit io.
	Capabilities map[string]any
	// Closers indexes capability closers by name, for host-side access
	// (console file browse) without starlark types.
	actorID    string
	actorEmail string
	Closers    map[types.CapabilityName]io.Closer
	closers    []io.Closer // build order, for Close
	// modules holds this session's compiled module attachments and the
	// per-session init cache; nil when none are attached.
	modules *moduleSet
	// streamScope is the execution scope armed for the in-flight exec,
	// or nil between execs. Written and read only under ExecMu; stale
	// streams resolve the current scope through it.
	streamScope *stream.Scope
}

// execContext builds the gate's ExecContext for one exec. The actor —
// the user who made this call — overrides the instance creator when set
// (shared workspaces); audit and policy input name the actor.
func (s *Session) execContext(execID string) capability.ExecContext {
	uid, mail := s.UserID, s.UserEmail
	if s.actorID != "" {
		uid, mail = s.actorID, s.actorEmail
	}
	return capability.ExecContext{
		ExecID:     execID,
		InstanceID: s.InstanceID,
		UserID:     uid,
		UserEmail:  mail,
		Labels:     s.Labels,
	}
}

// SetActor names the user acting for the next armed gate contexts; an
// empty id restores the instance creator. Callers hold ExecMu.
func (s *Session) SetActor(userID, email string) {
	s.actorID, s.actorEmail = userID, email
}

// Inspect snapshots the session globals: variable name to its Starlark
// repr. It takes ExecMu so the snapshot cannot observe a globals dict
// mid-mutation; values are rendered with String, so they are already
// safe to show — the caller still scrubs secret values as it does for
// exec output.
func (s *Session) Inspect(ctx context.Context) *InspectResult {
	s.ExecMu.Lock()
	defer s.ExecMu.Unlock()
	vars := map[string]string{}
	for varName, g := range s.Globals {
		if inspectBudget(g, maxInspectWork, 64) < 0 {
			vars[varName] = "<value omitted: inspection limit>"
		} else {
			vars[varName] = g.String()
		}
	}
	return &InspectResult{
		Variables: vars,
	}
}

const maxInspectWork = 64 << 10

var (
	maxInspectInt = starlark.MakeInt(1).Lsh(maxInspectWork)
	minInspectInt = starlark.MakeInt(-1).Lsh(maxInspectWork)
)

func inspectBudget(v starlark.Value, budget, depth int) int {
	budget -= 32
	if budget < 0 || depth == 0 {
		return -1
	}
	text := ""
	switch v := v.(type) {
	case starlark.String:
		text = string(v)
	case starlark.Bytes:
		text = string(v)
	case starlark.Int:
		if _, ok := v.Int64(); !ok {
			hi, _ := v.Cmp(maxInspectInt, 0)
			lo, _ := v.Cmp(minInspectInt, 0)
			if hi >= 0 || lo <= 0 {
				return -1
			}
			budget -= v.BigInt().BitLen()
		}
	case starlark.NoneType, starlark.Bool, starlark.Float, secretsStruct:
	case *stream.Stream:
		// Opaque handle: repr is safe and never pulls or renders body.
	case *starlark.Function:
		text = v.Name()
	case *starlark.Builtin:
		text = v.Name()
		if recv := v.Receiver(); recv != nil {
			budget -= len(recv.Type())
		}
	case *starlarkstruct.Module:
		text = v.Name
	case *starlarkstruct.Struct:
		budget = inspectBudget(v.Constructor(), budget, depth-1)
		for name, value := range v.Entries() {
			budget = inspectBudget(value, budget-len(name), depth-1)
			if budget < 0 {
				return -1
			}
		}
	case *starlark.Dict:
		for key, value := range v.Entries() {
			budget = inspectBudget(key, budget, depth-1)
			budget = inspectBudget(value, budget, depth-1)
			if budget < 0 {
				return -1
			}
		}
	case *starlark.List, starlark.Tuple, *starlark.Set:
		iter := v.(starlark.Iterable).Iterate()
		defer iter.Done()
		var elem starlark.Value
		for iter.Next(&elem) {
			budget = inspectBudget(elem, budget, depth-1)
			if budget < 0 {
				return -1
			}
		}
	default:
		return -1
	}
	if budget < 0 || len(text) > budget/4 {
		return -1
	}
	return budget - 4*len(text)
}

// Close revokes the gate and releases capability resources.
func (s *Session) Close() {
	s.Gate.Revoke()
	for _, c := range s.closers {
		_ = c.Close()
	}
}

// SessionCreation is the plain-data description of a session: whose it
// is and what it is granted. Everything in it derives from a
// runtime.CreateRequest after capability.NormalizeSpec.
type SessionCreation struct {
	InstanceID string
	UserID     string
	UserEmail  string
	Labels     map[string]string

	// Capabilities maps capability name to its validated, typed config.
	// io is granted even when absent.
	Capabilities   map[string]any
	Policies       []string
	Env            map[string]string
	MaxSteps       uint64
	MaxOutputBytes int64
	TestOnly       bool
	// Modules maps mount alias to the resolved, h1:-pinned module
	// trees attached to this session (EP-0017). Trees are verified
	// and compiled at session create; module init is lazy per load.
	Modules map[string]module.Tree
}

// SessionDeps are the live collaborators a session is wired to — the
// part of session creation that is not data.
type SessionDeps struct {
	Context  context.Context
	Registry *capability.Registry
	Limits   capability.ServerLimits
	Hooks    []capability.Hook
	Observer capability.Observer
	// Secrets backs secret injection and the `secrets` global; may be nil.
	Secrets *secrets.Set
	// Interrupt, when non-nil, grants the `interrupt` predeclared
	// module bound to this per-call host. Only the program serving path
	// sets it; instance exec sessions leave it nil and never see the
	// binding (extensions never receive it either).
	Interrupt *capinterrupt.Host
}

// NewSession builds the gate, capability bindings and predeclared
// globals for one instance. On error every capability built so far is
// closed.
func NewSession(d SessionDeps, c SessionCreation) (*Session, error) {
	if d.Context == nil {
		d.Context = context.Background()
	}
	labels := c.Labels
	if labels == nil {
		labels = map[string]string{}
	}
	gate := capability.NewGate(capability.GateOwner{
		InstanceID: c.InstanceID,
		UserID:     c.UserID,
		UserEmail:  c.UserEmail,
		Labels:     labels,
	}, d.Hooks, d.Observer)

	// env: frozen dict (env.get / env["X"] / env.keys()); secrets: names
	// only. Neither goes through the gate.
	envDict := starlark.NewDict(len(c.Env))
	for k, v := range c.Env {
		_ = envDict.SetKey(starlark.String(k), starlark.String(v))
	}
	envDict.Freeze()
	predeclared := stdlib.Modules()
	predeclared["env"] = envDict
	predeclared["secrets"] = secretsStruct{set: d.Secrets}

	// io is always granted, even when not listed in the spec.
	caps := maps.Clone(c.Capabilities)
	if caps == nil {
		caps = map[string]any{}
	}
	ioName := string(types.CapIO)
	if _, ok := caps[ioName]; !ok {
		if f, ok := d.Registry.Get(types.CapIO); ok {
			cfg, err := f.Validate(json.RawMessage(fmt.Sprintf(`{"max_output_bytes":%d}`, c.MaxOutputBytes)), d.Limits)
			if err != nil {
				return nil, err
			}
			caps[ioName] = cfg
		}
	}

	names := make([]string, 0, len(caps))
	for n := range caps {
		if n != string(types.CapExt) {
			names = append(names, n)
		}
	}
	sort.Strings(names)
	// ext is built last: its bindings compose the other capabilities.
	if _, ok := caps[string(types.CapExt)]; ok {
		names = append(names, string(types.CapExt))
	}

	s := &Session{
		Gate:         gate,
		Predeclared:  predeclared,
		Globals:      starlark.StringDict{},
		InstanceID:   c.InstanceID,
		UserID:       c.UserID,
		UserEmail:    c.UserEmail,
		Labels:       labels,
		Capabilities: caps,
		Closers:      map[types.CapabilityName]io.Closer{},
	}
	fail := func(err error) (*Session, error) {
		for _, cl := range s.closers {
			_ = cl.Close()
		}
		return nil, err
	}
	bindings := map[types.CapabilityName]starlark.Value{}
	for _, name := range names {
		f, ok := d.Registry.Get(types.CapabilityName(name))
		if !ok {
			return fail(fmt.Errorf("unknown capability %s", name))
		}
		val, closer, err := f.New(caps[name], capability.InstanceEnv{Context: d.Context, Gate: gate, Secrets: d.Secrets, Bindings: bindings, MaxSteps: c.MaxSteps, Policies: c.Policies, TestOnly: c.TestOnly})
		if err != nil {
			return fail(fmt.Errorf("capability %s: %s", name, err))
		}
		if closer != nil {
			s.closers = append(s.closers, closer)
			s.Closers[types.CapabilityName(name)] = closer
			if ioc, ok := closer.(*capio.Closer); ok {
				s.Out = ioc.B
				s.Displays = ioc.D
			}
		}
		predeclared[name] = val
		bindings[types.CapabilityName(name)] = val
	}
	if s.Out == nil {
		s.Out = capio.NewBuffer(c.MaxOutputBytes)
	}
	if s.Displays == nil {
		s.Displays = capio.NewDisplays()
	}
	// interrupt is granted by the caller (the program path), never by
	// the spec, and is deliberately kept out of the ext bindings map.
	if d.Interrupt != nil {
		predeclared[string(capinterrupt.Name)] = capinterrupt.Binding(d.Interrupt, gate)
	}
	var docs []capability.HelpEntry
	for _, name := range names {
		f, ok := d.Registry.Get(types.CapabilityName(name))
		if !ok {
			continue
		}
		docs = append(docs, f.Help(caps[name])...)
	}
	if d.Interrupt != nil {
		docs = append(docs, capinterrupt.Factory().Help(nil)...)
	}
	// Module mounts appear in help() as "modules" (the mount list) and
	// "@alias" (one mount's files).
	if len(c.Modules) > 0 {
		var mounts strings.Builder
		mounts.WriteString("Attached module mounts:\n")
		for _, alias := range slices.Sorted(maps.Keys(c.Modules)) {
			t := c.Modules[alias]
			ver := "draft"
			if t.Version > 0 {
				ver = fmt.Sprintf("v%d", t.Version)
			}
			fmt.Fprintf(&mounts, "@%s — %s %s\n", alias, t.Name, ver)
		}
		mounts.WriteString("load(\"@alias/path.star\", \"name\") imports a file; help(\"@alias\") lists a mount's files.\n")
		docs = append(docs, capability.HelpEntry{Name: "modules", Summary: "attached module mounts", Text: mounts.String()})
		for _, alias := range slices.Sorted(maps.Keys(c.Modules)) {
			var files strings.Builder
			t := c.Modules[alias]
			fmt.Fprintf(&files, "Module mount @%s (%s) files:\n", alias, t.Name)
			for _, name := range slices.Sorted(maps.Keys(t.Files)) {
				if name == module.ManifestFile {
					continue // the manifest is not loadable
				}
				fmt.Fprintf(&files, "load(\"@%s/%s\", ...)\n", alias, name)
			}
			docs = append(docs, capability.HelpEntry{Name: "@" + alias, Summary: "module mount", Text: files.String()})
		}
	}
	stdlib.BindHelp(predeclared, docs)
	predeclared["print"] = capio.PrintBuiltin(s.Out, gate)

	if err := ValidatePredeclared(predeclared); err != nil {
		return fail(err)
	}
	// Modules compile against the full session predeclared set and
	// verify their pinned h1: sums; a bad tree fails create closed.
	modules, err := compileModules(c.Modules, predeclared)
	if err != nil {
		return fail(err)
	}
	s.modules = modules
	return s, nil
}

// Error is the structured script error in an ExecResult.
type Error struct {
	Type      types.ExecErrorType `json:"type"` // syntax|runtime|policy_denied|out_of_scope|timeout|step_limit|memory_limit
	Message   string              `json:"message"`
	Backtrace string              `json:"backtrace,omitempty"`
}

// Result of one execution.
type Result struct {
	ExecID     string `json:"exec_id"`
	Output     string `json:"output"`
	Error      *Error `json:"error"`
	DurationMs int64  `json:"duration_ms"`
	Steps      uint64 `json:"steps"`
}

type InspectResult struct {
	Variables map[string]string `json:"variables"`
}

// ErrMemoryLimit is the cancel cause when the watchdog kills execs.
var ErrMemoryLimit = errors.New("exec memory limit exceeded")

// Engine executes Starlark programs and watches process heap.
type Engine struct {
	sem chan struct{} // bounds concurrent execs globally

	memLimit uint64
	sampler  func() uint64
	interval time.Duration

	runningMu sync.Mutex
	running   map[string]context.CancelCauseFunc

	stopWatch chan struct{}
	watchWg   sync.WaitGroup
}

// Option configures the engine.
type Option func(*Engine)

// WithMemoryLimit sets the process heap watchdog threshold in bytes.
// When bytes == 0 the watchdog is disabled.
func WithMemoryLimit(bytes uint64) Option {
	return func(e *Engine) { e.memLimit = bytes }
}

// WithHeapSampler overrides the heap usage sampler (for deterministic tests).
func WithHeapSampler(fn func() uint64) Option {
	return func(e *Engine) {
		if fn != nil {
			e.sampler = fn
		}
	}
}

// WithWatchdogInterval overrides how often the heap watchdog samples memory.
func WithWatchdogInterval(d time.Duration) Option {
	return func(e *Engine) {
		if d > 0 {
			e.interval = d
		}
	}
}

func defaultHeapSampler() func() uint64 {
	return func() uint64 {
		var m [1]metrics.Sample
		m[0].Name = "/memory/classes/heap/objects:bytes"
		metrics.Read(m[:])
		return m[0].Value.Uint64()
	}
}

func New(maxConcurrent int, opts ...Option) *Engine {
	if maxConcurrent <= 0 {
		maxConcurrent = 64
	}
	e := &Engine{
		sem:       make(chan struct{}, maxConcurrent),
		sampler:   defaultHeapSampler(),
		interval:  100 * time.Millisecond,
		running:   map[string]context.CancelCauseFunc{},
		stopWatch: make(chan struct{}),
	}
	for _, o := range opts {
		o(e)
	}
	if e.memLimit > 0 {
		e.watchWg.Add(1)
		go e.watchdog()
	}
	return e
}

// Close stops the watchdog goroutine.
func (e *Engine) Close() {
	close(e.stopWatch)
	e.watchWg.Wait()
}

// watchdog samples heap and cancels all running execs when over limit.
func (e *Engine) watchdog() {
	defer e.watchWg.Done()
	t := time.NewTicker(e.interval)
	defer t.Stop()
	for {
		select {
		case <-t.C:
			heap := e.sampler()
			if heap <= e.memLimit {
				continue
			}
			e.runningMu.Lock()
			n := len(e.running)
			for _, cancel := range e.running {
				cancel(ErrMemoryLimit)
			}
			e.runningMu.Unlock()
			if n > 0 {
				slog.Warn("exec memory limit exceeded; cancelled execs",
					"heap_bytes", heap, "limit", e.memLimit, "cancelled", n)
			}
			runtime.GC()
		case <-e.stopWatch:
			return
		}
	}
}

var fileOpts = &syntax.FileOptions{
	Set:             true,
	While:           true,
	TopLevelControl: true,
	GlobalReassign:  true,
	Recursion:       true,
}

// ValidatePredeclared rejects extras that shadow Starlark builtins.
func ValidatePredeclared(pre starlark.StringDict) error {
	for name := range pre {
		if name == "print" {
			continue // we deliberately override the print builtin
		}
		if _, ok := starlark.Universe[name]; ok {
			return fmt.Errorf("predeclared name %q shadows a builtin", name)
		}
	}
	return nil
}

// OutputReader returns the exec output buffer contents.
type OutputReader func() string

// Exec runs code in the session, returning a classified result. Code is
// executed as a REPL chunk directly in the session globals dict, so
// mutable values (lists, dicts) persist and stay mutable across execs.
// Capability bindings are re-injected each exec so user code cannot
// permanently shadow them.
func (e *Engine) Exec(
	ctx context.Context,
	s *Session, execID,
	code string,
	timeout time.Duration,
	maxSteps uint64,
	output OutputReader,
) Result {
	return e.ExecNamed(ctx, s, execID, "", code, timeout, maxSteps, output)
}

// ExecNamed is Exec with an optional source name: when name is non-empty
// the parsed file is named "<name>.star" so backtraces and syntax errors
// address the notebook section instead of the anonymous exec id.
func (e *Engine) ExecNamed(
	ctx context.Context,
	s *Session, execID, name,
	code string,
	timeout time.Duration,
	maxSteps uint64,
	output OutputReader,
) Result {
	start := time.Now()
	res := Result{ExecID: execID}

	select {
	case e.sem <- struct{}{}:
		defer func() { <-e.sem }()
	case <-ctx.Done():
		res.Error = &Error{Type: types.ErrTimeout, Message: "waiting for exec slot: " + ctx.Err().Error()}
		return res
	}

	s.ExecMu.Lock()
	defer s.ExecMu.Unlock()

	ctx, cancel := context.WithCancelCause(ctx)
	defer cancel(nil)
	if timeout > 0 {
		var tCancel context.CancelFunc
		ctx, tCancel = context.WithTimeout(ctx, timeout)
		defer tCancel()
	}

	thread := &starlark.Thread{Name: "exec " + execID}
	if maxSteps > 0 {
		thread.SetMaxExecutionSteps(maxSteps)
	}
	// The stream scope is bound to this exec's thread and context;
	// resolving the session's current scope lets stale handles fault
	// the live execution rather than their dead owner.
	sscope := stream.NewScope(ctx, thread, func() *stream.Scope { return s.streamScope })
	s.streamScope = sscope
	thread.SetLocal(stream.ThreadKey, sscope)
	thread.SetLocal(capability.ContextKey, sscope.Context())
	// Module attachments give exec chunks the @ mount namespace;
	// ordinary loads stay an error (no consumer source namespace).
	if s.modules != nil {
		thread.Load = s.modules.loadFunc(s.Predeclared, nil)
	}

	e.runningMu.Lock()
	e.running[execID] = cancel
	e.runningMu.Unlock()
	defer func() {
		e.runningMu.Lock()
		delete(e.running, execID)
		e.runningMu.Unlock()
	}()

	cancelDone := make(chan struct{})
	go func() {
		select {
		case <-ctx.Done():
			cause := context.Cause(ctx)
			if cause == nil {
				cause = ctx.Err()
			}
			thread.Cancel(cause.Error())
		case <-cancelDone:
		}
	}()
	defer close(cancelDone)

	s.Gate.Arm(s.execContext(execID))
	sscope.Activate()
	defer s.Gate.Disarm()
	// Safety net: a panic between activation and the explicit close
	// below still tears the scope down during unwinding, before Disarm.
	// Close is idempotent; the explicit close still runs first.
	defer func() {
		_ = sscope.Close()
		s.streamScope = nil
	}()

	// Re-inject capability bindings + modules so exec N-1 shadowing does
	// not leak into exec N.
	maps.Copy(s.Globals, s.Predeclared)

	source := execID + ".star"
	if name != "" {
		source = name + ".star"
	}
	f, err := fileOpts.Parse(source, code, 0)
	if err == nil {
		err = starlark.ExecREPLChunk(f, thread, s.Globals)
	}
	// Deterministic stream teardown while the gate is still armed, then
	// sticky-error reconciliation before the result is accepted: a
	// stream failure inside for/list/any or a swallowed builtin pull
	// must fail the exec with its original error. Real caller/timeout/
	// memory cancellation outranks it via the context cause.
	_ = sscope.Close()
	s.streamScope = nil
	if serr := sscope.Err(); serr != nil && context.Cause(ctx) == nil {
		err = serr
	}
	res.Steps = thread.ExecutionSteps()
	res.DurationMs = time.Since(start).Milliseconds()
	if output != nil {
		res.Output = output()
	}
	if err != nil {
		res.Error = classify(ctx, err, maxSteps, res.Steps)
	} else if maxSteps > 0 && res.Steps >= maxSteps {
		res.Error = &Error{Type: types.ErrStepLimit, Message: "exceeded execution step limit"}
	}
	return res
}

// classify maps an exec error to a stable error type without string
// matching: ctx cause first (timeout/memory_limit), then step exhaustion,
// then Go type assertions.
func classify(ctx context.Context, err error, maxSteps, steps uint64) *Error {
	var evalErr *starlark.EvalError
	var denied *capability.DeniedError
	msg := err.Error()
	bt := ""
	if errors.As(err, &evalErr) {
		bt = evalErr.Backtrace()
		msg = evalErr.Msg
	}

	// Real caller/deadline/memory cancellation outranks every other
	// classification — including a stream sticky error like a denied
	// close hook latched after the deadline fired.
	if cause := context.Cause(ctx); cause != nil || ctx.Err() != nil {
		switch {
		case errors.Is(cause, ErrMemoryLimit):
			return &Error{Type: types.ErrMemoryLimit, Message: msg, Backtrace: bt}
		default:
			return &Error{Type: types.ErrTimeout, Message: msg, Backtrace: bt}
		}
	}
	// Step-cap exhaustion likewise outranks a concurrent stream fault.
	if maxSteps > 0 && steps >= maxSteps {
		return &Error{Type: types.ErrStepLimit, Message: msg, Backtrace: bt}
	}

	if errors.Is(err, capability.ErrOutOfScope) || errors.Is(err, stream.ErrOutOfScope) {
		return &Error{Type: types.ErrOutOfScope, Message: msg, Backtrace: bt}
	}
	if errors.As(err, &denied) {
		return &Error{Type: types.ErrPolicyDenied, Message: denied.Error(), Backtrace: bt}
	}

	// Parse errors (syntax.Error) and resolve errors (resolve.ErrorList,
	// e.g. undefined names) are static errors.
	var synErr syntax.Error
	var resErr resolve.ErrorList
	if errors.As(err, &synErr) || errors.As(err, &resErr) {
		return &Error{Type: types.ErrSyntax, Message: msg, Backtrace: bt}
	}

	return &Error{Type: types.ErrRuntime, Message: msg, Backtrace: bt}
}
