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
type ObjectStore interface {
    Put(ctx context.Context, key string, body []byte, opts PutOptions) error
    Get(ctx context.Context, key string) ([]byte, ObjectMeta, error)
    Delete(ctx context.Context, key string) error
}

type KeyProvider interface {
    Seal(ctx context.Context, plaintext, aad []byte) ([]byte, error)
    Open(ctx context.Context, ciphertext, aad []byte) ([]byte, error)
    ActiveKeyID(ctx context.Context) (string, error)
}

type SecretSource interface {
    Resolve(ctx context.Context, ref string) ([]byte, error)
}
```

Important boundaries:

- These are deployment-resource interfaces, not tenant capabilities. Starlark cannot name buckets, cloud secret paths or provider resources.
- Provider errors are mapped to stable internal error kinds before reaching client-facing APIs.
- Local implementations use operator-configured paths and mounted Kubernetes Secrets. The GCP implementation uses Cloud Storage, Cloud KMS and Secret Manager through Application Default Credentials supplied by Workload Identity.
- Static cloud access keys are rejected in provider configuration. AWS/Azure implementations can later use pod identity/IRSA or Azure Workload Identity without changing callers.

`ObjectStore` stores only runtime objects. Artifact preview HTML is the first consumer. Keys include random object ids, workspace/instance hashes and expiry metadata; they are not sequential or user-controlled. The local object store applies the same TTL and size semantics so tests and local Kubernetes match cloud behavior.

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
