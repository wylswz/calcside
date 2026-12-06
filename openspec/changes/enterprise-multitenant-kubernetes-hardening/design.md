# Design

## Context

See `proposal.md` for the enterprise deployment motivation and scope. The current readiness assessment in `docs/gcp-public-cloud-readiness.md` identifies implementation facts that remain relevant because strict tenant isolation is still required:

- The API mounts `/internal/v1/*` on the client-facing `:8080` mux, uses one shared HMAC key, and accepts any syntactically valid worker address.
- `builtin.block_private_network` is opt-in, unrestricted `net` grants allow all ports, metadata headers are not blocked, and worker pods have no egress `NetworkPolicy`.
- `ExecMemoryLimit` is not wired into the engine, child `GOMEMLIMIT` exists only when cgroups are active, child environments use a denylist, and the Helm worker pod cannot actually write cgroups.
- Persistent serving uses a full mesh: every enabled application has one prepared replica on every worker, so total distinct applications are capped near the worker capacity of 128 regardless of worker count.
- PostgreSQL connections are unbounded and use pgx statement caching, hot paths scan or write too much, preview snapshots are API-pod-local, and several hot tables have no retention.
- Authentication and quota controls are process-global or per-workspace in ways that can be bypassed by creating more workspaces.
- The Helm chart defaults to a read-write-once API volume and per-pod migration init containers, which prevents safe multi-replica rolling deployment.

The target deployment is customer-controlled Kubernetes: local/on-prem Kubernetes, GKE, and later Azure AKS or AWS EKS under the same contract. Local providers are first-class because enterprises must be able to self-deploy without a specific cloud. GCP is the initial managed-cloud reference implementation; AWS/Azure providers are later implementations of the same interfaces, not separate product architectures.

## Goals / Non-Goals

**Goals:**

- Provide one Kubernetes-first enterprise deployment contract with client-facing and internal control-plane traffic separated.
- Introduce small cloud-resource interfaces that can be implemented locally, on GCP now, and on AWS/Azure later using managed identity.
- Close the launch-blocking tenant-isolation, quota, scheduler, database, lifecycle and observability holes listed as P0 in the readiness assessment.
- Keep dev mode and single-node local deployment usable without cloud dependencies.
- Preserve API compatibility except where the specs explicitly break insecure behavior.

**Non-Goals:**

- No Cloud Run implementation or compatibility shim.
- No migration of Starlark globals or durable `/work` snapshots; the existing `pluggable-instance-vfs` change remains the correct place for a durable VFS backend.
- No full AWS or Azure provider implementation in this change.
- No billing, marketplace or public self-serve signup system; enterprise onboarding and operator controls are enough for this scope.
- No service-mesh dependency. Mesh mTLS can strengthen the internal network later but is not required for the base chart.

## Decisions

### 1. Kubernetes is the only compute target

Keep the existing API `Deployment`, renderer `Deployment` and worker `StatefulSet` model and remove Cloud Run as a deployment alternative from launch documentation and examples. The chart must work on conformant Kubernetes. GKE Standard is the initial managed reference because it supports writable cgroup configuration or GKE Sandbox choices with clearer node control; other enterprise Kubernetes distributions use the same Helm contract with documented node requirements.

**Alternative considered:** hybrid Cloud Run API plus GKE workers. Rejected because it does not remove the stateful worker requirements, adds a second networking/IAM model, and complicates wildcard preview and internal service routing for no meaningful scale-to-zero benefit.

### 2. Split client-facing and internal API listeners

Run two HTTP listeners in the API process:

- client-facing `:8080`: console, REST API, auth, MCP, previews and health probes;
- internal `:8081`: `/internal/v1/*` node registration/synchronization/preparation and worker extension callbacks.

The client-facing ingress routes only to `:8080`. A separate ClusterIP service exposes `:8081`, and NetworkPolicy permits access only from worker pods. Worker `--api-addr` becomes an internal URL such as `http://calcside-internal:8081`.

Keep the existing HMAC-signed worker protocol, but add a nonce/timestamp replay cache and strict advertised-address validation. In Kubernetes, validation accepts the worker StatefulSet's pod-network CIDRs or headless DNS names configured by the operator. This is a pragmatic first boundary: it removes client-network exposure and prevents external endpoint registration without introducing a certificate provisioning dependency.

**Alternative considered:** mutual TLS as the only control-plane credential. Deferred because it requires certificate issuance/rotation machinery. The chart will be compatible with mesh mTLS, while the application-level nonce/HMAC checks still protect against replay at the HTTP boundary.

### 3. Introduce a narrow `cloud` resource abstraction

Add a small internal package, tentatively `server/internal/cloud`, with three interfaces:

```go
// TenantScope is constructed only by server-side authentication/access code
// after the active or owning workspace has been established. Clients never
// provide an authoritative scope object. Implementations reject the zero value.
type TenantScope struct { workspaceID string }

type ObjectStore interface {
    Put(ctx context.Context, scope TenantScope, kind ObjectKind, body []byte, opts PutOptions) (ObjectRef, error)
    Get(ctx context.Context, scope TenantScope, ref ObjectRef) ([]byte, ObjectMeta, error)
    Delete(ctx context.Context, scope TenantScope, ref ObjectRef) error
}

type KeyProvider interface {
    Seal(ctx context.Context, scope TenantScope, plaintext, aad []byte) ([]byte, error)
    Open(ctx context.Context, scope TenantScope, ciphertext, aad []byte) ([]byte, error)
    ActiveKeyID(ctx context.Context) (string, error)
}

type SecretSource interface {
    ResolveTenant(ctx context.Context, scope TenantScope, ref TenantSecretRef) ([]byte, error)
    ResolveOperator(ctx context.Context, ref OperatorSecretRef) ([]byte, error)
}
```

Tenant scoping is part of the interface contract, not a convention:

- `ObjectStore` callers never choose a complete raw object key. They pass a tenant scope and object kind; the provider generates a server-side random object ID inside a tenant namespace and returns an opaque `ObjectRef` bound to that namespace.
- Physical object names include a tenant namespace derived from the workspace ID plus a random object ID, for example `tenant/<workspace-hash>/<kind>/<random>`. Providers reject a reference whose namespace does not match the supplied scope before touching the backend.
- Tenant-owned encryption uses `TenantScope`; payload AAD additionally binds resource kind and stable resource ID. Opening ciphertext with the wrong tenant scope or wrong resource identity fails even when the same key version is active.
- `SecretSource.ResolveTenant` is only for tenant-owned logical secret references. Control-plane secrets use the separate `ResolveOperator` method so there is no ambient or implicit scope confusion. Tenants and Starlark still cannot name operator secret paths.
- Provider conformance tests must include wrong-workspace references for every implementation, not only happy-path local storage.

Important boundaries:

- These are deployment-resource interfaces, not tenant capabilities. Starlark cannot name buckets, cloud secret paths or provider resources.
- Provider errors are mapped to stable internal error kinds before reaching client-facing APIs.
- Local implementations use operator-configured paths and mounted Kubernetes Secrets. The GCP implementation uses Cloud Storage, Cloud KMS and Secret Manager through Application Default Credentials supplied by Workload Identity.
- Static cloud access keys are rejected in provider configuration. AWS/Azure implementations can later use pod identity/IRSA or Azure Workload Identity without changing callers.

`ObjectStore` stores only runtime objects. Artifact preview HTML is the first consumer. Keys include random object ids, workspace/instance hashes and expiry metadata; they are not sequential or user-controlled. The local object store applies the same TTL and size semantics so tests and local Kubernetes match cloud behavior.

#### Tenant-owned persistence uses the same rule

The store layer is part of the tenant boundary as well. Interfaces that read, mutate or delete tenant-owned rows must take the owning workspace scope and include `(workspace_id, resource_id)` in the underlying query. Bare-ID methods such as “get secret/application/module/run by id and then inspect its workspace” are removed for tenant-owned data. This is defense in depth below the access checker: even if a service forgets an authorization check or passes an ID from the wrong tenant, the storage interface cannot return another tenant's row.

Legacy public routes such as `/api/v1/instances/{id}` initially need a way to locate the owning tenant. That is handled by a dedicated narrow tenant locator, not general resource access:

- the locator accepts an opaque resource ID and returns only the owning workspace ID plus resource kind;
- it never returns secrets, specifications, files, object bytes, ciphertexts or user data;
- it is callable only by the access checker/tenant-resolution layer;
- after locating the tenant, the access decision is made and all real row access uses scoped store methods;
- share rows and other authorization metadata needed for cross-workspace sharing carry or are indexed by owning workspace so they can also be queried in scoped form;
- new or revised API contracts prefer explicit workspace-qualified parameters where product compatibility allows, but client-supplied workspace values are never trusted until authorization succeeds.

A wrong-tenant scoped lookup is indistinguishable from a missing resource at the service boundary (`not_found` or the existing hidden authorization error). Cross-tenant existence must not leak through differing backend errors.

#### Authentication establishes the active workspace

The authentication/principal layer is the only layer that resolves the caller's active workspace. On every request it:

1. authenticates the session or API key;
2. reads any client-supplied workspace hint as untrusted input;
3. defaults to the key's fixed workspace or the session user's personal workspace when no hint is present;
4. validates membership, key workspace binding, user/workspace suspension and operator restrictions; and
5. constructs the immutable active `TenantScope` carried by the service actor.

Services, stores and cloud providers must not reinterpret workspace query parameters, headers or path fragments. They consume the authenticated actor/scope passed down from the auth and access layers.

There are two related but distinct scopes:

- **Active tenant scope** — the workspace in which the authenticated identity is currently acting. It is produced by authentication and is authoritative for workspace list/create operations.
- **Resource tenant scope** — the workspace that owns a specific resource. It is produced by the access layer after tenant resolution and authorization, and is the scope passed to tenant-owned persistence, object storage, key management and tenant secret access.

For normal workspace operations the two scopes are the same. Legacy id-addressed shared resources can have a different owning workspace; in that case the access layer must first prove the share/membership authorization, then use the owning workspace as the resource tenant scope. The caller's active workspace is never silently switched, and a client cannot forge either scope.

### 4. Move preview snapshots out of API memory

Replace `ArtifactPreviews.snapshots` with metadata plus body storage in the shared object store. The random preview id and ticket remain the bearer capability. The API still checks instance liveness before serving and does not make preview objects durable beyond their short TTL.

PostgreSQL is the fallback metadata index when object storage is local or unavailable to multiple replicas; object bytes still go through the `ObjectStore` interface. This avoids loading HTML bodies into SQL hot paths while preserving lookup consistency across API replicas.

**Alternative considered:** Memorystore/Redis. Rejected as a required dependency because local Kubernetes and small enterprise deployments should not need another managed service; object storage already matches the runtime-artifact abstraction requested for launch.

### 5. Envelope encryption with versioned keys

Refactor `vaultcipher` behind the `KeyProvider` contract. Version ciphertexts with a compact header containing format version and key id. The local provider uses the existing configured 32-byte key as key version `local-v1`. The GCP provider generates or uses a data-encryption key protected by Cloud KMS and never exposes key material in configuration.

Vault AAD changes from user/name to stable workspace/secret identity. A migration re-encrypts existing secrets once; runs and interrupt payloads retain their old AAD version in ciphertext metadata so historical rows can be opened during migration.

### 6. Make network isolation fail closed

Network defense becomes a server-enforced invariant rather than an optional policy:

- force private/link-local/loopback/metadata/special-use blocking for tenant egress, even when `policies: []`;
- add GCP Private Google Access VIPs, NAT64/Teredo and IPv4-mapped forms;
- restrict unrestricted `net` grants to ports 80 and 443;
- forbid `Metadata-Flavor`, `X-Google-Metadata-Request` and equivalents on initial requests and redirects;
- enforce per-exec request count, upload bytes and cumulative response bytes in the `net` capability;
- emit audit metadata for budget denials without response bodies.

`--net-allow-cidrs` remains an operator-controlled exemption for development/proxy use, but production Helm values default it empty. Helm ships worker egress `NetworkPolicy` denying cloud metadata and private/cluster destinations except required DNS and internal API traffic.

### 7. Wire memory and process limits end to end

Remove the dead split between `ExecMemoryLimit` and `InstanceMemoryMax` by defining two explicit controls:

- engine heap watchdog limit (`exec-memory-limit`) passed into `engine.New`;
- child process memory limit (`instance-memory-max`) enforced by cgroup where available and always translated into child `GOMEMLIMIT` plus `GOMAXPROCS=1`.

The supervisor uses a strict environment allowlist rather than a denylist. Where writable cgroups are available, each child gets `memory.max`, `memory.swap.max`, `cpu.max` and `pids.max`. On non-cgroup platforms the worker logs the degraded kernel-isolation state but still applies `GOMEMLIMIT` and engine heap enforcement.

The Helm worker gets a mode for GKE writable cgroups: Guaranteed QoS, explicit CPU/memory requests and limits, minimal capabilities, and either a root-owned init path or documented node configuration. GKE Sandbox (`gvisor`) remains an alternative for kernel isolation but cannot replace memory accounting because writable child cgroups are not delegated there.

### 8. Replace full-mesh persistent placement with bounded replicas

Change the scheduler from `P × W` full mesh to per-application desired replicas:

- `persistent_instances` gains `min_replicas`, `max_replicas` and scheduling state fields;
- default production values are `min_replicas=1`, `max_replicas=2` for redundancy;
- reconciliation chooses the least-loaded eligible workers while preserving deterministic rendezvous ordering as a tie-breaker;
- leases still use boot/incarnation/epoch fences, but renewal is batched by worker and node;
- draining workers are excluded immediately rather than after heartbeat expiry.

This preserves no-transparent-retry semantics and keeps capacity horizontal: adding a worker adds unused slots instead of another copy of every application.

Schema migration removes or raises the fixed `capacity <= 128` check after capacity becomes cluster-sharded. Existing rows migrate to one minimum and two maximum replicas.

### 9. Bound PostgreSQL behavior and make retention a first-class job

Add store configuration to the API/worker runtime rather than relying on Go defaults:

- `CALCSIDE_DB_MAX_OPEN_CONNS`, `MAX_IDLE_CONNS`, `CONN_MAX_LIFETIME`, `CONN_MAX_IDLE_TIME`;
- PostgreSQL uses `PreferSimpleProtocol=true` or the pgx simple-protocol equivalent by default so transaction-mode pooling works;
- migration DSN and runtime DSN become separate Helm secret keys.

Hot-path remediation:

- rewrite execution activity as a bounded SQL aggregate/window query;
- make instance listing paginated or explicitly bounded;
- batch audit inserts and serving lease renewals;
- skip SQLite dummy `UPDATE` statements on PostgreSQL;
- batch or cache immutable lookup paths where authorization semantics permit, without caching mutable role decisions;
- add indexes for expiry, sessions, runs, audit and serving hot paths;
- add a primary key or stable identity to `application_releases`.

Add a retention loop in the API leader-elected/lease-guarded path (or a single replica job) for expired sessions, terminal executions, audit events, interrupt/run residue and serving history. Retention is configured per table class and dry-run observable in metrics.

### 10. Make quota admission transactional and global

Change user quota checks from per-workspace/count-then-create to database-backed admission. For instances, insert a quota reservation row or atomically count/admit in the same transaction that creates the instance. Application, key, secret, provider, module and release creation use table- or workspace-scoped locks plus count checks inside the same transaction.

User quotas are global across workspaces. Workspace creation itself is capped per user. Existing dev defaults remain generous; production Helm sets enterprise-safe values.

### 11. Add tenant suspension and non-enumerating collaboration

Add `suspended_at` / status fields to users and workspaces. The auth/access path checks them per request so existing sessions and keys stop working immediately. Suspension transitions terminate or fence active instances and persistent replicas through the normal store/service path rather than direct process manipulation.

Operator admin endpoints are minimal and operator-only: list/search tenant metadata, suspend/restore user or workspace, revoke sessions/keys, and stop active execution capacity. They are not general database browsers and redact secrets by construction.

Workspace member/share creation moves to invite records with neutral responses. Existing direct memberships remain valid; migration creates accepted invitations for current members or marks them legacy-active.

### 12. Harden authentication, rate limits and HTTP lifecycle

Replace the process-global basic-login bucket with composite buckets keyed by account and source IP. Add a small rate-limit middleware abstraction backed by PostgreSQL or local memory depending on deployment. PostgreSQL bucketing is fixed-window and deliberately approximate; correctness requirement is noisy-neighbor containment, not exact metering.

Expensive endpoints receive per-IP plus per-principal limits. Cookie `Secure` defaults from an HTTPS console origin unless explicitly overridden. Logout mutating routes receive CSRF protection. Interrupt resume tokens move from query string to JSON body or `Authorization: Bearer`; the query form is rejected after a migration window rather than silently accepted.

Configure `http.Server` and outbound client timeouts while exempting or deliberately sizing long-running exec/SSE paths. Gin trusted proxies are explicit so client IP rate limits cannot be spoofed through untrusted `X-Forwarded-For`.

### 13. Make lifecycle, errors and observability production-safe

Shutdown ordering becomes:

1. mark worker/API unready and stop new placement;
2. stop accepting new client-facing or internal work;
3. drain HTTP handlers up to the drain deadline;
4. flush audit and key-use buffers;
5. terminate remaining children and close stores/object providers.

Renderer closes its HTTP listener before draining worker threads. Worker termination reports replicas as stopped without renewing heartbeat eligibility.

Logging moves to JSON `slog` with redaction of cookies and authorization headers. Recovery middleware no longer dumps raw requests. Client-facing 500 responses use a generic message plus request id; detailed errors are logged server-side.

Add Prometheus-compatible metrics first, with OpenTelemetry tracing behind configuration. `/metrics` is internal-only. `/readyz` checks database connectivity and required object storage without exposing details. This is intentionally pragmatic: full trace semantic coverage can evolve, but launch requires correlation across API and worker boundaries.

### 14. Helm and migration rollout changes

The chart becomes production-safe by default for PostgreSQL:

- `persistence.enabled=false` for the API runtime;
- no API migration init container; migrations are a Helm hook Job or separately applied release job;
- client-facing and internal Services plus NetworkPolicies;
- worker StatefulSet headless DNS or validated pod IP mode, with explicit selection;
- Workload Identity annotations on distinct API/worker service accounts;
- no static cloud credential secret keys;
- rolling API deployment with at least two replicas in production examples.

The readiness document is rewritten as an enterprise Kubernetes deployment and hardening guide. GCP/GKE is one managed reference architecture; local Kubernetes examples use local object/key providers and carry equal weight.


### 15. Formal verification is designed before implementation

Concurrency- and consistency-sensitive implementation must not start with ad-hoc Go code. For each high-risk state machine, the first implementation artifact is an updated or new Quint model plus its validation harness design. Production code starts only after the relevant model typechecks, scenario tests pass, and the intended MBT or trace-validation mapping is documented.

| Area | Quint artifact | Validation direction | Required safety properties |
|---|---|---|---|
| Bounded persistent placement | Extend `specs/quint/scheduler.qnt` | Quint → Go MBT replay | Replica count respects per-application bounds; capacity scales with workers; epoch/boot/lease fences hold; draining nodes receive no new claims; batched renewal cannot extend terminal or stale replicas |
| Internal control plane and worker lifecycle | Extend `specs/quint/protocol.qnt` and `worker.qnt` | Go → Quint trace validation for real concurrency | Replayed or stale registrations cannot join; out-of-boundary addresses never become routable; draining workers stop receiving work before child teardown; overlapping boots cannot split-brain serving |
| Atomic quotas, suspension and invitations | Add `specs/quint/tenant_guardrails.qnt` or extend `access.qnt` if the state remains small | Quint → Go MBT replay over transactional store operations | Concurrent admissions never exceed global quota; suspension revokes effective access on the next request; unaccepted invitations grant no access; restoration requires an explicit operator transition and never happens implicitly |
| Instance loss, restore and shutdown ordering | Extend `instance_manager.qnt` / `worker.qnt` as needed | Mixed: deterministic MBT for lifecycle transitions, Go → Quint traces for real shutdown concurrency | Dead routes are invalidated exactly once; lost instances do not wedge as running; shutdown does not both drain and attract new work; child teardown ordering preserves audit/lease visibility |
| Runs and interrupt resume state | Reuse and extend `runs.qnt` only if token transport changes state transitions | Existing scenario/unit coverage plus MBT where state changes | First successful resume still wins; token transport does not create replay or double-dispatch states |

#### Model blueprint: bounded placement (`scheduler.qnt`)

State extensions:

- `PersistentInstance.targetReplicas`: bounded desired non-terminal replica count for one application.
- `ServingNode.draining`: true once SIGTERM or operator drain starts; draining nodes may finish existing work but are ineligible for claims.
- `ServingNode.capacity`: worker-local concurrent replica capacity, independent of the total number of applications in the cluster.
- Replica fences remain boot/incarnation/epoch/lease based; batching must not weaken those fences.

Actions added or changed:

- `setReplicaTarget(iid, target)` changes desired placement count without rewriting active replica epochs.
- `drainNode(nid)` makes a live node ineligible before heartbeat expiry.
- `reconcileBounded` computes a deficit/surplus from live non-terminal replicas and chooses candidates only among live non-draining eligible workers.
- `claimReplica(iid, nid)` remains a deterministic execution primitive so MBT can replay Quint's chosen candidate exactly.
- `renewReplicaBatch(rids)` atomically renews only matching live non-terminal fences and leaves stale, terminal or mismatched replicas unchanged.

Required invariants:

- Live non-terminal replicas per application never exceed `targetReplicas`.
- No claim is created on a draining, expired, historical-boot or capacity-full node.
- Total schedulable placement is not capped by the number of workers; a scenario must place more applications than workers when per-node capacity allows it.
- Epochs remain unique and monotonic per application even when claims happen in batches or after reconciliation retries.
- Batched renewal never extends a terminal replica or a replica whose boot/incarnation/epoch no longer matches the store fence.

Required scenarios:

1. A newly registered worker starts empty and receives only deficit-driven claims, not one replica of every application.
2. Draining a worker before heartbeat expiry prevents new claims while preserving existing lease visibility.
3. Scale-up and scale-down converge without violating per-application bounds.
4. A renewal batch containing valid, stale and terminal replicas updates only valid rows.

Harness design: extend the existing Quint → Go MBT replay. Use injected `Now`, `DisableAutoReconcile`, deterministic `ClaimCandidate` and explicit `Reconcile` invocation. Map abstract application/replica/node IDs through the existing bidirectional tables and assert store equivalence after every state.

#### Model blueprint: internal enrollment, replay and drain (`protocol.qnt` / `worker.qnt`)

State extensions:

- API-side replay cache entries keyed by `(worker identity, nonce)` with expiry timestamps.
- Signed registration/sync messages carrying `nonce`, `timestamp`, advertised address, boot id and incarnation.
- Address classification for loopback, link-local, private, public and operator-allowed worker CIDRs.
- Worker phase extended with `draining` before `closing`.

Actions added or changed:

- `deliverRegistration` validates timestamp freshness, nonce uniqueness, signature boundary and advertised-address class.
- `replayMessage` duplicates any previously valid network message without creating fresh acceptance.
- `expireNonce` models cache-window eviction without permitting same-window replay.
- `beginDrain` stops assignment acceptance before child teardown, while `finishShutdown` prevents resurrection by delayed sync responses.

Required invariants:

- A replayed, stale-timestamp or reused-nonce registration never creates or mutates live membership.
- Every routable advertised address satisfies the configured worker-address boundary; static route-listener separation is additionally proved by listener unit tests because it is wiring rather than a concurrent state machine.
- Once drain begins, no new replica assignment is accepted even if delayed sync messages arrive.
- Overlapping boots still cannot split-brain local replica ownership.
- Delayed registration or sync responses after shutdown cannot make a closed worker ready again.

Harness design: use Go → Quint trace validation because real registration, heartbeat, shutdown and network delivery are concurrent. Tests wrap the API store/control-plane boundary and worker node-agent boundary to record linearized events `(action, arguments, committed post-state)`. Generated `.qnt` run tests or snapshot validators consume those events. Cryptographic HMAC correctness remains conventional unit/property testing; Quint models nonce ordering, freshness and state transitions, not byte-level cryptography.

#### Model blueprint: tenant guardrails (`tenant_guardrails.qnt` or `access.qnt`)

State extensions:

- User and workspace suspension bits plus explicit operator transition history.
- Global per-user usage for instances/applications and per-workspace entity usage.
- Resource ownership mapping from every tenant-owned object/row to exactly one workspace.
- Authenticated active-workspace assignment for sessions and keys, separate from resource ownership.
- In-flight admission attempts that either reserve capacity transactionally or abort without effect.
- Invitation states `pending`, `accepted`, `expired` and `revoked`, with externally neutral request outcomes.

Actions added or changed:

- `admitCreate(user, workspace, resource)` performs one transaction that checks suspension, quota and capacity then inserts usage/resource.
- `suspendUser` / `restoreUser` and `suspendWorkspace` / `restoreWorkspace` are explicit operator transitions.
- `invite`, `acceptInvite`, `expireInvite` and `revokeInvite` model membership consent.
- `scopedRead` / `scopedWrite` access resources only through an explicit workspace scope.
- `activateWorkspace` is an authentication-layer transition that validates membership/key binding before changing active scope.
- Concurrent duplicate admissions for the same remaining quota slot are explicit interleavings.

Required invariants:

- Committed usage never exceeds global or workspace quota in any post-transaction state.
- Suspended users/workspaces cannot admit new work; restoration requires an explicit operator action and never happens as a side effect of login, key use or quota release.
- Pending, expired or revoked invitations do not create membership or resource access.
- Acceptance of one invitation cannot consume or reveal another user's invitation.
- Failed/admitted-but-aborted operations release reservations exactly once.
- A successful scoped read or write implies `resource.workspace == scope.workspace`; wrong-tenant access never returns or mutates tenant data.
- Workspace-addressed operations use the authenticated active scope, and no action can fabricate a scope for a workspace the identity cannot activate or otherwise access through an explicit share.

Harness design: prefer Quint → Go MBT over service/store transaction primitives. Expose a test primitive equivalent to `TryAdmitCreate` that commits or aborts atomically. Use deterministic user/workspace/resource ID mapping and a fake clock for invitation expiry. True database race coverage remains a PostgreSQL concurrent integration test; its linearized committed outcomes can also be replayed through the same Quint model.

#### Model blueprint: route recovery and shutdown (`instance_manager.qnt` / `worker.qnt`)

State extensions:

- API-side worker route cache states `valid`, `invalidating`, `invalid` and `unknown`, tagged with membership generation/boot.
- Notebook instance states `running`, `lost`, `restoring` and `restored` as observed through worker-route failure.
- Connection-generation identity so a stale disconnect cannot invalidate a newer route.

Actions added or changed:

- `loseWorkerConnection(generation)` invalidates only the matching route generation.
- `rediscoverWorker(boot, generation)` installs a fresh route without resurrecting stale generations.
- `markNotebookLost` and `restoreNotebook` synchronize user-visible instance state with route recovery.
- `beginShutdown` and `finishShutdown` close the race between placement, in-flight invokes and teardown.

Required invariants:

- No invoke is sent through a route known to be invalid or unknown.
- A stale disconnect event cannot invalidate a newer connection generation.
- Lost instances do not remain indefinitely indistinguishable from running instances after membership expiry.
- Restore is idempotent and cannot resurrect terminal/deleted instances.
- Shutdown admits no new work after drain begins, while already admitted work retains deterministic teardown/audit ordering.

Harness design: deterministic lifecycle transitions are replayed Quint → Go where possible. Real worker disconnect/reconnect and SIGTERM tests are validated Go → Quint through linearized route-invalidation and child-lifecycle events. Kernel cgroup byte enforcement is outside Quint; Quint proves ordering/visibility while container or host integration tests prove enforcement.

Validation design rules:

- Keep Quint constants and test runtime constants aligned explicitly, as the existing scheduler harness does for lease duration and node TTL.
- Separate deterministic decisions from heuristic selection where replay needs exact action control; test heuristic quality separately.
- Commit small deterministic ITF fixtures so ordinary `go test` remains offline, while `make quint-mbt` can generate fresh randomized traces.
- For real concurrent shutdown, network loss and SQL lock interleavings, record linearized store/protocol events in Go and validate them against Quint instead of forcing deterministic replay.
- Every new invariant must have at least one adversarial scenario test or randomized invariant run; a typecheck alone is not sufficient.
- Kernel enforcement facts such as cgroup memory bytes remain integration-test responsibilities; Quint models lifecycle visibility and ordering, not Linux kernel behavior.

## Risks / Trade-offs

- **Large cross-cutting migration** → Land behind configuration and compatibility defaults, with SQLite/dev tests plus PostgreSQL conformance; split implementation into independently verifiable tasks.
- **Bounded persistent replicas reduce cold-start performance** → Keep one warm minimum replica and allow higher maxima for high-traffic or high-trust workspaces; measure cold-start latency in benchmark tests.
- **Strict network blocking may break private enterprise connectors** → Retain operator-controlled CIDR exemptions, but keep them outside tenant control and audit their use.
- **Object storage adds latency to preview creation** → Preview writes are small and short-lived; use bounded buffers, direct object writes, and metrics rather than reintroducing pod-local authoritative state.
- **GCP KMS latency and availability affect secret resolution** → Cache wrapped DEKs in memory for a short bounded period and fail closed; never cache plaintext tenant secrets beyond the existing injection lifetime.
- **Invite-only membership changes UX** → Preserve existing members and provide a migration path; neutral responses avoid enumeration while still showing invitation status to workspace managers.
- **Distributed rate limits are approximate** → Use conservative limits and database-backed fixed windows; exact metering remains future work.
- **mTLS is not mandatory in the base chart** → Internal listener isolation, NetworkPolicy, CIDR validation and nonce/HMAC close the immediate launch-blocking exposure; mesh mTLS can be layered without API changes.

## Migration Plan

1. Add new schema columns, indexes, retention metadata, invite tables and suspension fields using expand-only migrations. Backfill existing rows with safe defaults.
2. Deploy a version that can read both old and new ciphertexts, interrupt token transports and preview storage records.
3. Run one-time re-encryption/migration for vault secrets and payload rows; keep old key version decryptable until every row is rewritten.
4. Roll out workers before API enforcement where possible so new resource limits and control-plane clients exist before strict validation is enabled.
5. Move `/internal/v1/*` listeners in two steps: dual-mount internally during rollout, then remove client-facing mounting after all workers use the internal address.
6. Enable strict SSRF, secret-domain and query-token rejection behind explicit production rollout flags; remove legacy acceptance after the migration window.
7. Rollback is Helm revision rollback plus restoring the previous schema-compatible application version. Destructive schema changes are prohibited until all replicas run the new version.

## Open Questions

None. GCP is the initial managed-cloud reference; future AKS/EKS providers intentionally remain outside this implementation while sharing the same interfaces.
