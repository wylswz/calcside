package subproc

import (
	"context"
	"errors"
	"fmt"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"strings"
	"sync"
	"testing"
	"time"

	"calcside/internal/capability"
	"calcside/internal/node"
	"calcside/internal/runtime"
	"calcside/internal/types"
)

const childEnv = "CALCSIDE_SUBPROC_TEST_CHILD"

// TestMain doubles as the instance process: the supervisor under test
// re-executes this test binary with childEnv set.
func TestMain(m *testing.M) {
	if os.Getenv(childEnv) == "1" {
		if err := RunChild(os.Stdin, os.Stdout, nil); err != nil {
			fmt.Fprintln(os.Stderr, "child:", err)
			os.Exit(1)
		}
		os.Exit(0)
	}
	os.Exit(m.Run())
}

var owner = runtime.Owner{UserID: "usr_1", Email: "u@x.com"}

func newSupervisor(t *testing.T, mut func(*Options)) *Supervisor {
	t.Helper()
	o := Options{
		Path: os.Args[0],
		Args: []string{},
		// atexit_sleep_ms: a -race child otherwise lingers 1s on exit.
		Env: []string{childEnv + "=1", "GORACE=atexit_sleep_ms=0"},
		Child: ChildConfig{Node: node.Config{
			Limits: capability.ServerLimits{
				DefaultTTL:     15 * time.Minute,
				MaxTTL:         24 * time.Hour,
				MaxExecTimeout: 5 * time.Minute,
			},
			ExtCacheDir: t.TempDir(),
		}},
	}
	if mut != nil {
		mut(&o)
	}
	s, err := New(o)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(s.Close)
	return s
}

func create(t *testing.T, s *Supervisor, id string) {
	t.Helper()
	_, err := s.Create(context.Background(), &runtime.CreateRequest{
		InstanceID: id, Owner: owner,
		Spec:      []byte(`{"capabilities":{}}`),
		ExpiresAt: time.Now().Add(time.Hour),
	})
	if err != nil {
		t.Fatalf("create %s: %v", id, err)
	}
}

func run(t *testing.T, s *Supervisor, id, execID, code string) (*runtime.ExecResponse, error) {
	t.Helper()
	return s.Exec(context.Background(), &runtime.ExecRequest{
		InstanceID: id, Owner: owner, ExecID: execID, Code: code,
	})
}

func TestGlobalsPersistAcrossExecs(t *testing.T) {
	s := newSupervisor(t, nil)
	create(t, s, "ins_1")
	if _, err := run(t, s, "ins_1", "e1", "x = [1]\ndef n():\n  return len(x)"); err != nil {
		t.Fatal(err)
	}
	// Functions and mutable values survive between execs because the
	// child process — not a snapshot — holds the globals.
	resp, err := run(t, s, "ins_1", "e2", "x.append(2)\nprint(n(), x)")
	if err != nil || resp.Result.Error != nil || resp.Result.Output != "2 [1, 2]\n" {
		t.Fatalf("exec: err=%v res=%+v", err, resp)
	}
	ins, err := s.Inspect(context.Background(), &runtime.InspectRequest{InstanceID: "ins_1", Owner: owner})
	if err != nil || ins.Variables["x"] != "[1, 2]" {
		t.Fatalf("inspect: err=%v vars=%v", err, ins)
	}
}

// TestSourceNameThroughChild proves the section source name survives
// the per-instance subprocess boundary: a failing sectioned exec's
// error addresses "<name>.star" inside the child, not the exec id —
// remote/subprocess backtraces name the notebook section (EP-0022).
func TestSourceNameThroughChild(t *testing.T) {
	s := newSupervisor(t, nil)
	create(t, s, "ins_src")
	resp, err := s.Exec(context.Background(), &runtime.ExecRequest{
		InstanceID: "ins_src", Owner: owner, ExecID: "exe_s1",
		SourceName: "load_data", Code: "print(undefined_thing)",
	})
	if err != nil {
		t.Fatal(err)
	}
	if resp.Result.Error == nil {
		t.Fatalf("expected script error, got %+v", resp.Result)
	}
	blob := resp.Result.Error.Message + "\n" + resp.Result.Error.Backtrace
	if !strings.Contains(blob, "load_data.star") {
		t.Fatalf("child error does not name the section source: %q", blob)
	}
	if strings.Contains(blob, "exe_s1.star") {
		t.Fatalf("child error used the anonymous exec id: %q", blob)
	}
}

func TestCompletionContextThroughChild(t *testing.T) {
	s := newSupervisor(t, nil)
	create(t, s, "ins_completion")
	if _, err := run(t, s, "ins_completion", "e", "counter = 1"); err != nil {
		t.Fatal(err)
	}
	out, err := s.Inspect(context.Background(), &runtime.InspectRequest{InstanceID: "ins_completion", Owner: owner, CompletionsOnly: true})
	if err != nil || out.Completions == nil || out.Variables != nil {
		t.Fatalf("child completions: %v %+v", err, out)
	}
	for _, symbol := range out.Completions.Symbols {
		if symbol.Name == "counter" && symbol.Detail == "int" {
			return
		}
	}
	t.Fatal("missing child variable")
}

func TestInspectWithoutMemoryCap(t *testing.T) {
	s := newSupervisor(t, nil)
	create(t, s, "ins_1")
	ins, err := s.Inspect(context.Background(), &runtime.InspectRequest{InstanceID: "ins_1", Owner: owner})
	if err != nil || ins.ResourceUsages != (runtime.ResourceUsages{}) {
		t.Fatalf("inspect: err=%v resp=%+v, want zero resource usages", err, ins)
	}
}

func TestInstancesAreSeparateProcesses(t *testing.T) {
	s := newSupervisor(t, nil)
	create(t, s, "a")
	create(t, s, "b")
	pa, _ := s.get("a")
	pb, _ := s.get("b")
	if pa.cmd.Process.Pid == pb.cmd.Process.Pid || pa.cmd.Process.Pid == os.Getpid() {
		t.Fatalf("instances share a process: %d %d", pa.cmd.Process.Pid, pb.cmd.Process.Pid)
	}
	if _, err := run(t, s, "a", "e1", "v = 1"); err != nil {
		t.Fatal(err)
	}
	resp, err := run(t, s, "b", "e1", "print(v)")
	if err != nil || resp.Result.Error == nil {
		t.Fatalf("globals leaked across instances: err=%v res=%+v", err, resp)
	}
}

func TestDeleteEndsProcess(t *testing.T) {
	s := newSupervisor(t, nil)
	create(t, s, "ins_1")
	p, _ := s.get("ins_1")

	// A wrong owner is rejected by the child and must not end it.
	_, err := s.Delete(context.Background(), &runtime.DeleteRequest{InstanceID: "ins_1", Owner: runtime.Owner{UserID: "usr_2"}})
	if !errors.Is(err, runtime.ErrNotOwner) || p.exited() {
		t.Fatalf("foreign delete: err=%v exited=%v", err, p.exited())
	}

	if _, err := s.Delete(context.Background(), &runtime.DeleteRequest{InstanceID: "ins_1", Owner: owner}); err != nil {
		t.Fatal(err)
	}
	if !p.exited() || s.Count() != 0 {
		t.Fatalf("process survived delete: exited=%v count=%d", p.exited(), s.Count())
	}
	if _, err := run(t, s, "ins_1", "e1", "1"); !errors.Is(err, runtime.ErrNotFound) {
		t.Fatalf("exec after delete: %v", err)
	}
}

func TestCrashedChildIsNotFound(t *testing.T) {
	s := newSupervisor(t, nil)
	create(t, s, "ins_1")
	p, _ := s.get("ins_1")
	_ = p.cmd.Process.Kill()
	<-p.done
	if _, err := run(t, s, "ins_1", "e1", "1"); !errors.Is(err, runtime.ErrNotFound) {
		t.Fatalf("exec on crashed child: %v", err)
	}
	if s.Count() != 0 {
		t.Fatalf("crashed child still routed")
	}
}

func TestReapEndsExpiredInstances(t *testing.T) {
	now := time.Now()
	s := newSupervisor(t, func(o *Options) {
		o.ReapGrace = time.Minute
		o.Now = func() time.Time { return now }
	})
	create(t, s, "ins_1")
	p, _ := s.get("ins_1")
	s.Reap()
	if s.Count() != 1 {
		t.Fatal("reaped a live instance")
	}
	now = now.Add(2 * time.Hour)
	s.Reap()
	if s.Count() != 0 || !p.exited() {
		t.Fatalf("expired instance not reaped: count=%d exited=%v", s.Count(), p.exited())
	}
}

func TestMaxInstances(t *testing.T) {
	s := newSupervisor(t, func(o *Options) { o.MaxInstances = 1 })
	create(t, s, "a")
	_, err := s.Create(context.Background(), &runtime.CreateRequest{
		InstanceID: "b", Owner: owner, Spec: []byte(`{"capabilities":{}}`),
	})
	if !errors.Is(err, runtime.ErrTooMany) {
		t.Fatalf("want too_many, got %v", err)
	}
}

func TestBadSpecKillsChild(t *testing.T) {
	s := newSupervisor(t, nil)
	_, err := s.Create(context.Background(), &runtime.CreateRequest{
		InstanceID: "a", Owner: owner, Spec: []byte(`{"capabilities":{"nope":{}}}`),
	})
	if err == nil || !strings.Contains(err.Error(), "nope") {
		t.Fatalf("want bad capability error, got %v", err)
	}
	if s.Count() != 0 {
		t.Fatal("failed create left a process routed")
	}
}

func TestNetworkPolicyThroughChild(t *testing.T) {
	target := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) { fmt.Fprint(w, "ok") }))
	defer target.Close()
	authority := strings.TrimPrefix(target.URL, "http://")
	s := newSupervisor(t, nil)
	for _, tc := range []struct {
		id, spec string
	}{
		{"default", fmt.Sprintf(`{"capabilities":{"net":{"allow_hosts":[%q]}}}`, authority)},
		{"selected", fmt.Sprintf(`{"capabilities":{"net":{"allow_hosts":[%q]}},"policies":["builtin.block_private_network"]}`, authority)},
		{"none", fmt.Sprintf(`{"capabilities":{"net":{"allow_hosts":[%q]}},"policies":[]}`, authority)},
	} {
		_, err := s.Create(context.Background(), &runtime.CreateRequest{InstanceID: tc.id, Owner: owner, Spec: []byte(tc.spec), ExpiresAt: time.Now().Add(time.Hour)})
		if err != nil {
			t.Fatal(err)
		}
		resp, err := run(t, s, tc.id, "network", fmt.Sprintf(`print(net.get(%q)["body"])`, target.URL))
		if err != nil {
			t.Fatal(err)
		}
		if resp.Result.Error == nil || !strings.Contains(resp.Result.Error.Message, runtime.BlockPrivateNetworkPolicy) {
			t.Fatalf("%s: expected mandatory child policy denial: %+v", tc.id, resp)
		}
	}
}

func TestArtifactExportThroughChild(t *testing.T) {
	s := newSupervisor(t, nil)
	ctx := context.Background()
	_, err := s.Create(ctx, &runtime.CreateRequest{InstanceID: "ins_artifact", Owner: owner, Spec: []byte(`{"capabilities":{"fs":{}}}`), ExpiresAt: time.Now().Add(time.Hour)})
	if err != nil {
		t.Fatal(err)
	}
	result, err := run(t, s, "ins_artifact", "write", `fs.write("report.csv", "id,value\nA,001\n"); fs.write("index.html", '<script type="module">import "./view.js";</script>'); fs.write("view.js", "window.child=1;")`)
	if err != nil || result.Result.Error != nil {
		t.Fatal("write failed")
	}
	out, err := s.Export(ctx, &runtime.ExportRequest{InstanceID: "ins_artifact", Owner: owner, Paths: []string{"report.csv"}})
	if err != nil || out.Error != nil || len(out.Files) != 1 || string(out.Files[0].Content) != "id,value\nA,001\n" || len(out.Audit.Events) == 0 {
		t.Fatalf("child export: %v", err)
	}
	out, err = s.Export(ctx, &runtime.ExportRequest{InstanceID: "ins_artifact", Owner: owner, Paths: []string{"index.html"}, PreviewMode: "interactive"})
	if err != nil || out.Error != nil || len(out.Files) != 1 || !strings.Contains(string(out.PreviewHTML), "data:text/javascript;charset=utf-8;base64,") || len(out.Audit.Events) != 4 {
		t.Fatalf("child inline preview: %v", err)
	}

	out, err = s.Export(ctx, &runtime.ExportRequest{InstanceID: "ins_artifact", Owner: owner, Paths: []string{"report.csv", "missing.txt"}, Recursive: true})
	if err != nil || out.Error == nil || len(out.Files) != 0 || len(out.Audit.Events) == 0 {
		t.Fatal("partial child export or missing failure audit")
	}
}

func TestLocalExtensionSourceThroughChild(t *testing.T) {
	root := filepath.Join(t.TempDir(), "contrib")
	dir := filepath.Join(root, "myext", "0.1.0")
	if err := os.MkdirAll(dir, 0o755); err != nil {
		t.Fatal(err)
	}
	for name, data := range map[string]string{
		"capability.yaml": "name: myext\nversion: 0.1.0\nops: [{name: hello}]\n",
		"main.star":       "def hello():\n    return 42\n",
	} {
		if err := os.WriteFile(filepath.Join(dir, name), []byte(data), 0o644); err != nil {
			t.Fatal(err)
		}
	}
	s := newSupervisor(t, func(o *Options) { o.Child.Node.ExtLocalRoots = []string{root} })
	_, err := s.Create(context.Background(), &runtime.CreateRequest{
		InstanceID: "ins_ext", Owner: owner,
		Spec:      []byte(`{"capabilities":{"ext":{"myext":{"source":"contrib/myext@0.1.0"}}}}`),
		ExpiresAt: time.Now().Add(time.Hour),
	})
	if err != nil {
		t.Fatal(err)
	}
	out, err := run(t, s, "ins_ext", "exec_ext", "print(ext.myext.hello())")
	if err != nil || out.Result.Error != nil || out.Result.Output != "42\n" {
		t.Fatalf("extension exec: err=%v res=%+v", err, out)
	}
}

// Create after Close must reject without spawning — a fetch that lands
// post-teardown cannot register a new child.
func TestCreateAfterClose(t *testing.T) {
	s := newSupervisor(t, nil)
	s.Close()
	_, err := s.Create(context.Background(), &runtime.CreateRequest{
		InstanceID: "inst_x", Spec: []byte(`{"capabilities":{"fs":{}}}`),
		ExpiresAt: time.Now().Add(time.Hour),
	})
	if !errors.Is(err, runtime.ErrNotRunning) {
		t.Fatalf("want ErrNotRunning, got %v", err)
	}
	if s.Count() != 0 {
		t.Fatal("create after close spawned a child")
	}
}

// A create racing Close either fully registers or fully fails — no
// child may escape the teardown snapshot.
func TestCreateCloseRace(t *testing.T) {
	s := newSupervisor(t, nil)
	done := make(chan struct{})
	var wg sync.WaitGroup
	for i := 0; i < 4; i++ {
		wg.Add(1)
		go func(i int) {
			defer wg.Done()
			_, _ = s.Create(context.Background(), &runtime.CreateRequest{
				InstanceID: fmt.Sprintf("inst_%d", i),
				Spec:       []byte(`{"capabilities":{"fs":{}}}`),
				ExpiresAt:  time.Now().Add(time.Hour),
			})
		}(i)
	}
	s.Close()
	wg.Wait()
	close(done)
	<-done
	if s.Count() != 0 {
		t.Fatal("children escaped the teardown snapshot")
	}
}

// instanceEnvironment must apply a strict allowlist to parent env, drop
// control-plane/cloud/Kubernetes variables even from Options.Env, and
// always inject bounded GOMEMLIMIT and GOMAXPROCS.
func TestInstanceEnvironmentAllowlistAndBounds(t *testing.T) {
	parent := []string{
		"PATH=/usr/bin:/bin",
		"TZ=UTC",
		"GORACE=atexit_sleep_ms=0",
		"KUBERNETES_SERVICE_HOST=10.96.0.1",
		"KUBERNETES_SERVICE_PORT=443",
		"GOOGLE_APPLICATION_CREDENTIALS=/var/run/secrets/gcp.json",
		"AWS_SECRET_ACCESS_KEY=do-not-leak",
		"CALCSIDE_WORKER_SHARED_KEY=do-not-leak",
		"CALCSIDE_API_ADDR=http://internal:8081",
		"CALCSIDE_DATABASE_URL=postgres://secret",
		"UNEXPECTED_OPERATOR_VAR=do-not-leak",
	}
	extra := []string{
		"CALCSIDE_SUBPROC_TEST_CHILD=1",
		"CALCSIDE_WORKER_SHARED_KEY=do-not-leak-extra",
		"KUBERNETES_TOKEN=do-not-leak-extra",
		"GOOGLE_CLOUD_PROJECT=do-not-leak-extra",
	}
	out := instanceEnvironment(parent, extra, 128<<20, 1)
	got := map[string]string{}
	for _, e := range out {
		k, v, ok := strings.Cut(e, "=")
		if !ok {
			t.Fatalf("malformed env entry %q", e)
		}
		if strings.Contains(v, "do-not-leak") {
			t.Fatalf("sensitive value leaked into child env: %s", e)
		}
		got[k] = v
	}
	for _, forbidden := range []string{
		"KUBERNETES_SERVICE_HOST",
		"KUBERNETES_SERVICE_PORT",
		"KUBERNETES_TOKEN",
		"GOOGLE_APPLICATION_CREDENTIALS",
		"GOOGLE_CLOUD_PROJECT",
		"AWS_SECRET_ACCESS_KEY",
		"CALCSIDE_WORKER_SHARED_KEY",
		"CALCSIDE_API_ADDR",
		"CALCSIDE_DATABASE_URL",
		"UNEXPECTED_OPERATOR_VAR",
	} {
		if _, exists := got[forbidden]; exists {
			t.Fatalf("forbidden env %q present in child env: %v", forbidden, got)
		}
	}
	if got["PATH"] != "/usr/bin:/bin" || got["TZ"] != "UTC" || got["GORACE"] != "atexit_sleep_ms=0" || got["CALCSIDE_SUBPROC_TEST_CHILD"] != "1" {
		t.Fatalf("expected allowlisted vars missing: %v", got)
	}
	if got["GOMEMLIMIT"] != fmt.Sprintf("%d", 128<<20) {
		t.Fatalf("GOMEMLIMIT=%q want %d", got["GOMEMLIMIT"], 128<<20)
	}
	if got["GOMAXPROCS"] != "1" {
		t.Fatalf("GOMAXPROCS=%q want 1", got["GOMAXPROCS"])
	}
}

func TestExecMemoryLimitIsolatedPerChild(t *testing.T) {
	s := newSupervisor(t, func(o *Options) {
		o.Child.Node.ExecMemoryLimit = 48 << 20
	})
	create(t, s, "hog")
	create(t, s, "neighbor")

	// Neighbor runs well below the heap limit.
	resp, err := run(t, s, "neighbor", "n1", "print(1 + 2)")
	if err != nil || resp.Result.Error != nil || resp.Result.Output != "3\n" {
		t.Fatalf("neighbor pre-exec: err=%v res=%+v", err, resp)
	}

	// Hog allocates past 48 MiB and keeps spinning briefly so the 100ms
	// heap watchdog fires and classifies the exec as memory_limit.
	hogCode := `
buf = []
for i in range(16):
  buf.append("x" * (4 << 20))
s = 0
for i in range(5000000):
  s += i
`
	resp, err = run(t, s, "hog", "h1", hogCode)
	if err != nil {
		t.Fatalf("hog rpc error (expected classified memory_limit): %v", err)
	}
	if resp.Result.Error == nil || resp.Result.Error.Type != types.ErrMemoryLimit {
		t.Fatalf("expected memory_limit for hog, got %+v", resp.Result)
	}

	// Neighboring instance process is completely unaffected.
	resp, err = run(t, s, "neighbor", "n2", "print('still-alive')")
	if err != nil || resp.Result.Error != nil || resp.Result.Output != "still-alive\n" {
		t.Fatalf("neighbor post-hog: err=%v res=%+v", err, resp)
	}
}
