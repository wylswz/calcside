# Formal Specifications (Quint)

Executable [Quint](https://quint-lang.org/) formal specifications for Calcside's core control-plane, runtime, security, and planning components.

## Modules

- **`scheduler.qnt`** — Durable serving control plane and scheduler (`server/cmd/calcside/internal/scheduler`, `server/cmd/calcside/internal/service/serving`, `server/cmd/calcside/internal/gormstore/serving.go`):
  - Node boot & incarnation fencing, per-node lease blocking across boots/generations/releases, bounded per-application replica targets, draining workers, horizontal capacity scaling, batched lease renewal fence safety, epoch-chained CAS, terminal immutability, and generation-isolated backoff.
- **`worker.qnt`** — Worker node agent and subprocess supervisor (`server/internal/nodeagent`, `server/internal/runtime/subproc`):
  - Registration & `/readyz`, RTT-subtracted clock-independent lease conversion, 2-slot report reservation accounting, uncertain-delete `AuditOnly` safety, keepalive monotonicity, drain-before-shutdown ordering with in-flight invoke completion, delayed-sync rejection, and supervisor isolation/bounds.
- **`protocol.qnt`** — Composed Scheduler ↔ Worker protocol over an asynchronous, lossy network with independent skewed wall clocks and overlapping worker reboots:
  - Proves end-to-end that local monotonic expiry never exceeds the DB lease in physical time, internal enrollment enforces listener/signature/address boundaries and replay-nonce freshness, cache eviction never opens a same-window replay hole, and drain/route-generation invalidation prevents split-brain or post-shutdown resurrection.
- **`runs.qnt`** — Durable application runs and interrupt/resume state machine (`server/cmd/calcside/internal/service/run`):
  - Terminal run immutability, no replay of completed steps, pinned release execution across newer publishes, step chain limit, `Unknown` on transport uncertainty, stale-dispatch recovery, and bound `int_` key revocation.
- **`instance_manager.qnt`** — In-process `instance.Manager` and route/notebook recovery (`server/internal/runtime/instance`, `server/cmd/calcside/internal/service/sandbox`):
  - Shared namespace/quota disjointness, bounded serialized invoke queue, in-flight lease snapshot pinning, fresh-session isolation per invoke, `exec_id` deduplication, `requestMu`/stream-close/audit-drain/`Gate.Disarm` ordering, generation-tagged dead-route invalidation, idempotent lost-notebook restore, and graceful shutdown ordering.
- **`access.qnt`** — Authorization, bound API keys, and transactional password-session revocation (`server/cmd/calcside/internal/service/access`, `server/cmd/calcside/internal/auth`):
  - Role ∩ key ceiling ∩ shares, `RevokeBoundKeys` on resource death, bound key and `int_` key isolation, no existence leaks (`NotFound` before `Forbidden`), and atomic session invalidation on password change.
- **`tenant_guardrails.qnt`** — Enterprise multi-tenant guardrails (`server/internal/cloud`, `server/cmd/calcside/internal/auth`, `server/cmd/calcside/internal/service/access`, `server/cmd/calcside/internal/gormstore`):
  - Atomic global/workspace quota admission and single-release reservations, immediate suspension revocation with explicit operator restoration, non-enumerating invitation consent and invitee isolation, authoritative active-workspace selection, and workspace-scoped resource access.
- **`notebook.qnt`** — Notebook dependency graph and staleness planner (`server/internal/notebook`):
  - Transitive staleness propagation, closure-touching blocking diagnostics (`graph_blocked`) vs. non-blocking `parse_error`, topological freshness post-condition, upstream failure stopping downstream (`upstream_failed`), and bulk `once` skipping.

## Running Validation

Install Quint (`@informalsystems/quint`, pinned >= 7 days old, e.g. `0.35.0`):

```bash
npm install -g @informalsystems/quint@0.35.0
```

Run typechecking, scenario tests, and randomized invariant exploration across all 7 modules:

```bash
make quint-check
```

You can override sample count and trace depth:

```bash
make quint-check QUINT_SAMPLES=5000 QUINT_STEPS=30
```
