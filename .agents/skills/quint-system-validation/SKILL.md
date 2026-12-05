---
name: quint-system-validation
description: Validate Calcside's real Go implementations against formal Quint specifications in specs/quint/. Use when adding or running model-based testing (MBT) with Quint --mbt ITF traces, implementing Trace Validation from Go execution logs into Quint, decoupling Go modules for deterministic step-by-step replay, or handling randomness and concurrency between Quint specs and Go code.
---

# Quint System Validation

Validate that Calcside's real Go code conforms to the formal specifications in `specs/quint/`.

## 1. Choosing the Validation Direction

Two complementary directions cover different risk surfaces:

| Direction | What it checks | Best suited modules in `specs/quint/` |
|---|---|---|
| **Quint → Go (MBT Trace Replay)** | Every behavior allowed by the spec works identically in the real system (completeness across long edge-case chains). | `scheduler.qnt`, `access.qnt`, `notebook.qnt`, `runs.qnt` |
| **Go → Quint (Trace Validation)** | Every execution produced by the real concurrent/randomized system stays inside the spec's allowed transitions (safety under real concurrency). | `protocol.qnt`, `worker.qnt`, `instance_manager.qnt`, `Scheduler.Reconcile` |

*Note: `--mbt` traces only contain enabled (valid) transitions. Keep unit/conformance tests for rejected/error paths (e.g. stale CAS, historical boot rejection, expired leases).*

---

## 2. Workflow A: Quint → Go (MBT Trace Replay)

Reference implementation:
- ITF parser: `server/internal/quintmbt/itf.go`
- Replay harness: `server/cmd/calcside/internal/service/serving/scheduler_mbt_test.go`
- Seed fixtures: `server/cmd/calcside/internal/service/serving/testdata/scheduler_mbt_*.itf.json`
- Spec: `specs/quint/scheduler.qnt`

### Step 1: Prepare Go modules for deterministic step-by-step control
1. **Inject clocks and stores**: Pass `Now func() time.Time` and `Store` through `Options` so `"tick"` advances a fake clock (`1 tick == 1s` or chosen unit).
2. **Decouple implicit side effects**: Separate master/control-plane actions from scheduler/background actions (e.g., `serving.Options.DisableAutoReconcile = true` prevents `RegisterNode` and `SyncNode` from implicitly running `Reconcile`).
3. **Separate decision from execution**: Extract deterministic execution primitives (e.g., `Scheduler.ClaimCandidate` and `OrderedCandidates`) so MBT can replay Quint's chosen `nid` directly while unit tests cover the placement heuristic.
4. **Align spec constants and semantics**: Match test `Options` (`LeaseDuration = 3s`, `NodeTTL = 5s`) and spec constants (`BASE_BACKOFF = 5`, `MAX_BACKOFF = 300`, `setInstanceEnabled` generation bump, `publishRelease` identical-release no-op) 1-to-1 with the real store.

### Step 2: Generate `--mbt` ITF traces
Quint `0.35.0` emits `mbt::actionTaken` and `mbt::nondetPicks` in each ITF state when `--mbt` is passed:

```bash
quint run --mbt --out-itf=path/to/trace_{seq}.itf.json \
  --max-samples=20 --n-traces=20 --max-steps=25 \
  --backend=typescript --invariant=invAll specs/quint/<spec>.qnt
```

- Commit a small deterministic `--seed` batch under `testdata/` so `go test ./...` runs offline without requiring Node/Quint.
- Support an env override (e.g. `CALCSIDE_QUINT_MBT_DIR`) and a `Makefile` target (`make quint-mbt`) to generate and replay fresh randomized traces on demand.

### Step 3: Write the Go replay driver
1. Load the trace via `quintmbt.LoadTrace(path)`.
2. Seed initial state (matching Quint's `init`) and maintain bidirectional ID maps (e.g. `instIDs["i1"] -> "pin_..."`, `repIDs[1] -> "srp_..."`) so randomly generated Go IDs map cleanly to Quint's abstract IDs.
3. For each state `idx >= 1`:
   - Read `act, err := stVal.ActionTaken()` and `picks, err := stVal.NondetPicks()`.
   - Decode picks with `AsOption()`, `AsString()`, `AsInt64()`, `AsBool()`, `AsVariant()`.
   - Dispatch to the real Go method/store call.
   - Assert **after every step** that the real store/service state matches the Quint post-state (`nodes`, `instances`, `replicas`, etc.).

---

## 3. Handling Randomness & Nondeterminism in Replay

1. **Environmental nondeterminism (wall clock, UUIDs, PRNG, jitter)**:
   - Eliminate at the test boundary via injected `Now`, fixed PRNG seeds, and ID mapping tables.
2. **Internal policy choices (load balancing, rendezvous selection, map order)**:
   - Prefer splitting the deterministic execution primitive (e.g. `ClaimCandidate`) from the selection heuristic (`Reconcile`).
   - Alternatively, map the real system's chosen entity to Quint's entity dynamically, or assert abstract state equivalence / invariants.
3. **True concurrency (goroutine interleavings, network loss/reordering, SQL lock races)**:
   - Use **Trace Validation (Workflow B)** instead of forcing offline step-by-step replay.

---

## 4. Workflow B: Go → Quint (Trace Validation)

Use this when testing real concurrent execution, async network delivery, or independent skewed clocks:

1. **Record linearized events in Go**: Wrap the `Store` or transport boundary in tests to record each committed action `(action, args)` and/or post-state snapshot in linearizable order.
2. **Validate in Quint using either pattern**:
   - **Action + assertion replay (`quint test`)**: Emit a `.qnt` `run` test chaining `.then(action(args))` and `.expect(stateMatches and invAll)`. Any violated precondition or state mismatch fails `quint test` at the exact step.
   - **State snapshot matching (`quint run` / `quint verify`)**: Import the spec into a validation module with `var traceIdx: int` and a `traceStep` action (`traceIdx < TRACE.length()`, `step`, `matchesSnapshot(TRACE[traceIdx])`, `traceIdx' = traceIdx + 1`), then check that `traceIdx == TRACE.length()` is reachable. A deadlock means the real system produced a state/transition forbidden by the spec.

---

## 5. Verification Commands

```bash
# Spec typecheck, scenario tests, and invariant simulation
make quint-check

# Generate 20 fresh scheduler MBT traces and replay against Go with -race
make quint-mbt

# Run committed MBT fixtures + unit tests in Go
cd server && go test -race ./internal/quintmbt/... ./cmd/calcside/internal/scheduler/... ./cmd/calcside/internal/service/serving/...
```
