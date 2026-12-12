# Tasks

## 1. Formal verification design before implementation

- [x] 1.1 Update `specs/quint/scheduler.qnt` for bounded per-application replicas, draining workers, capacity scaling and batched lease renewal before scheduler implementation, and verify `quint typecheck`, scenario tests and invariant simulation pass
- [x] 1.2 Extend `specs/quint/protocol.qnt` and `worker.qnt` for internal enrollment, replay nonces, advertised-address boundaries, drain ordering and route invalidation, and verify the new scenario tests and `invAll` simulation pass
- [x] 1.3 Add `specs/quint/tenant_guardrails.qnt` or extend `access.qnt` for atomic quota admission, suspension revocation, invitation consent and workspace-scoped resource access and active-workspace selection, and verify adversarial interleavings cannot exceed quota, grant access before acceptance, forge a workspace scope or read another tenant's resource
- [x] 1.4 Extend instance/worker lifecycle models for dead-route invalidation, lost-instance restore and shutdown ordering, and verify model scenarios cover overlapping boots and termination during in-flight work
- [x] 1.5 Implement the MBT/trace-validation harness scaffolding for each updated model according to the design blueprint, including injected clocks, deterministic primitives, ID mapping and linearized Go event capture, and verify the scaffolding is in place before production code tasks begin
- [x] 1.6 Generate or update committed deterministic ITF fixtures and Makefile targets needed for offline replay, and verify `make quint-check` plus the relevant committed Go replay tests pass before implementation proceeds


## 2. Tenant-scoped resource access foundation

- [x] 2.1 Add `TenantScope`, tenant-bound object/secret reference types and constructors that reject empty or malformed workspace scope, and verify unit tests cover zero-value and cross-tenant misuse
- [x] 2.2 Refactor tenant-owned Store interfaces and GORM implementations so tenant data reads, writes and deletes require workspace scope in addition to resource identity, and verify compile-time or static checks prove bare-ID tenant getters no longer exist
- [x] 2.3 Add the narrow legacy tenant locator for opaque unqualified resource IDs, restricted to the access/tenant-resolution layer and returning only owning workspace plus resource kind, and verify tests prove it cannot expose specs, files, ciphertexts, secrets or object bytes
- [x] 2.4 Move active-workspace resolution into the authentication/principal layer and update access checker plus service call paths so resource tenant scope is established server-side before store/object/key/secret operations, verifying cross-workspace scoped lookups return non-enumerating not-found behavior
- [x] 2.5 Add or backfill owning-workspace fields/indexes needed for scoped authorization metadata, shares and tenant locator lookups in both migration dialects, and verify migration checksum/lockstep tests pass

## 3. Cloud resource abstraction foundation

- [x] 3.1 Add the tenant-scoped internal object-storage, key-provider and secret-source interfaces plus provider configuration parsing, and verify startup-validation unit tests reject unknown or inconsistent providers
- [x] 3.2 Implement the local runtime object store with tenant-namespaced server-generated keys, TTL, byte limits and delete semantics, and verify conformance tests pass for expiry, wrong-workspace rejection, isolation and error mapping
- [x] 3.3 Implement the local versioned key provider with backward-compatible opening of existing ciphertexts, and verify vaultcipher unit tests cover key ids, rotation, wrong-AAD and wrong-tenant failures
- [x] 3.4 Implement local Kubernetes secret-source resolution from mounted files or environment-backed development configuration with separate tenant/operator scopes, and verify missing required secrets fail before serving
- [x] 3.5 Add GCP Cloud Storage, Cloud KMS and Secret Manager providers using Application Default Credentials/Workload Identity, and verify unit tests with fake clients prove tenant scope enforcement and prove no static credential configuration is accepted
- [x] 3.6 Wire the providers into API/worker dependency injection and document provider selection in `docs/` and chart values, verifying the documented local configuration starts successfully

## 4. Kubernetes topology and internal control plane

- [x] 4.1 Split API serving into client-facing `:8080` and internal `:8081` listeners while temporarily dual-mounting internal routes for rollout, and verify listener tests prove `/internal/v1/*` is absent from the client-facing mux
- [x] 4.2 Add nonce/timestamp replay protection and configured worker-address boundary validation to registration and sync callbacks, and verify tests reject replayed requests and out-of-range advertised addresses
- [x] 4.3 Update worker configuration and Helm environment so workers register through the internal service address, and verify a disposable API/worker integration test registers and heartbeats through `:8081`
- [x] 4.4 Add internal Service, worker egress NetworkPolicy, API ingress separation and distinct workload-identity service accounts to `charts/calcside`, and verify `make helm-lint` plus rendered-manifest tests pass
- [x] 4.5 Move migrations from per-pod init containers to a release-scoped Kubernetes Job, default API persistence off, and verify rendered multi-replica API deployment uses rolling update without a read-write-once runtime PVC
- [x] 4.6 Transform the GCP readiness material into an enterprise Kubernetes deployment and hardening guide covering local Kubernetes first-class plus the GKE/Cloud SQL/Cloud Armor/GCS/KMS reference, and verify the documentation no longer presents Cloud Run as a supported path

## 5. Runtime tenant isolation and resource containment

- [x] 5.1 Make private/link-local/loopback/cloud-metadata blocking mandatory in `net`, expand blocked CIDRs, restrict unrestricted grants to ports 80/443, block metadata headers through redirects, and verify SSRF and DNS-rebinding unit tests pass
- [x] 5.2 Add per-exec network request-count, upload-byte and cumulative response-byte budgets with audit-safe denial metadata, and verify capability tests prove traffic after budget exhaustion is never sent
- [x] 5.3 Wire `ExecMemoryLimit` into engine construction or remove the dead setting in favor of one documented heap limit, and verify memory-limit tests classify exhaustion without killing neighboring instances
- [x] 5.4 Replace child process environment scrubbing with a strict allowlist and always inject bounded `GOMEMLIMIT` and `GOMAXPROCS`, and verify supervisor tests prove control-plane and Kubernetes variables are absent
- [x] 5.5 Add cgroup `memory.max`, `memory.swap.max`, `cpu.max` and `pids.max` handling plus the Helm/runtime changes needed for GKE writable cgroups, and verify `make test-cgroup` or its container equivalent passes
- [x] 5.6 Enforce VFS file-entry quotas for files and directories with validated server maximums, and verify fs tests cover implicit directories and over-limit rejection

## 6. Secrets, encryption and runtime objects

- [x] 6.1 Refactor vault and run/interrupt encryption onto the tenant-scoped versioned key-provider interface with workspace/secret identity AAD, and verify migration tests can open old rows, write new versioned rows and reject wrong-workspace opens
- [x] 6.2 Require explicit secret injection hosts/domains for newly usable vault secrets and migrate or mark legacy secrets, and verify API and capability tests reject arbitrary-host injection
- [x] 6.3 Resolve only the selected LLM provider's referenced secrets at call time, and verify provider tests prove unused workspace provider secrets never enter the execution boundary
- [x] 6.4 Store artifact preview bodies and metadata through tenant-scoped shared runtime object storage with short TTLs, and verify artifact tests cover expiry, replacement, size limits, cross-workspace rejection and provider-error sanitization
- [x] 6.5 Prove multi-replica preview behavior with an integration test that writes through one API instance and reads through another using the same object store
- [x] 6.6 Move interrupt resume tokens from URL query strings to request body or bearer authorization after the compatibility window, and verify API/e2e tests reject query tokens and accept the new transport

## 7. Persistent serving capacity and routing recovery

- [x] 7.1 Add persistent-instance replica target and scheduling-state fields to both migration dialects and store models, and verify migration checksum/lockstep tests pass
- [x] 7.2 Implement bounded per-application replica placement using least-loaded eligible workers with deterministic tie-breaking, and verify scheduler unit tests prove new workers are not full-mesh members
- [x] 7.3 Remove or raise the fixed worker-capacity schema ceiling once placement is sharded, and verify a scheduler/store test demonstrates capacity increasing when workers are added
- [x] 7.4 Batch serving lease renewal and avoid heartbeat-triggered full reconciliation, and verify PostgreSQL/store tests bound query and transaction counts for many replicas
- [x] 7.5 Add worker draining state to membership and placement, and verify terminating workers receive no new replicas or invokes before heartbeat expiry
- [x] 7.6 Evict cached worker routes on connection loss or expired membership and connect the failure to notebook lost/restore handling, and verify regression tests cover restarted workers and sanitized errors

## 8. Datastore reliability, hot paths and retention

- [x] 8.1 Add database pool configuration, simple-protocol PostgreSQL behavior and startup validation, and verify PostgreSQL integration tests pass through transaction-pooling-compatible settings
- [x] 8.2 Separate runtime and migration DSN configuration in code, Helm and docs, and verify the API can start without migration privileges when migrations are disabled
- [x] 8.3 Rewrite execution activity as a bounded database aggregate and bound or paginate instance listing, and verify SQL tests prove full execution history is not loaded into memory
- [x] 8.4 Batch audit inserts and serving bookkeeping writes, remove SQLite-only dummy updates on PostgreSQL, and verify PostgreSQL instrumentation or query-count tests pass
- [x] 8.5 Add missing primary keys and hot-path indexes through expand-only migrations in both dialects, and verify migration lockstep, checksum and rollback-safety checks pass
- [x] 8.6 Implement retention pruning for expired sessions, terminal executions, audit events, interrupts/runs and serving history with operator configuration, and verify retention tests delete only expired terminal data

## 9. Tenant guardrails, quotas and abuse control

- [x] 9.1 Add user/workspace suspension fields, store operations and access enforcement, and verify auth/access tests prove existing sessions and keys stop working on the next request
- [x] 9.2 Add minimal operator admin endpoints for tenant inspection, suspension/restoration, key/session revocation and execution termination, and verify route-access and redaction tests pass
- [x] 9.3 Make suspension terminate or fence active instances and persistent replicas, and verify integration tests show suspended tenants cannot consume worker capacity
- [x] 9.4 Implement atomic global per-user quota admission for instances and applications across all workspaces, and verify concurrent-create tests cannot exceed remaining quota
- [x] 9.5 Add workspace-count and workspace entity-count limits for keys, secrets, policies, modules, releases and LLM providers, and verify API tests return explicit limit errors
- [x] 9.6 Add per-user or per-workspace concurrency caps for exec, invoke, draft tests, previews and render requests, and verify noisy-neighbor tests preserve capacity for another tenant
- [x] 9.7 Implement per-IP plus per-account/key rate limiting for login, account provisioning, instance creation, exec, invoke, MCP and policy validation, and verify tests prove one attack source does not globally lock out others
- [x] 9.8 Replace direct email member/share addition with non-enumerating invitations or an equivalent blind flow, migrate existing members compatibly, and verify API and console tests cannot distinguish registered from unregistered emails

## 10. Hardened lifecycle, errors and observability

- [x] 10.1 Configure client-facing/internal server timeouts, trusted-proxy handling and outbound worker/render client deadlines, and verify slow-header and hung-worker tests complete within configured deadlines
- [x] 10.2 Default secure cookies from HTTPS console origins, enforce CSRF on logout and mutations, bound auth request bodies, and verify auth middleware regression tests pass
- [x] 10.3 Sanitize client-facing 5xx responses behind request correlation ids while logging underlying errors server-side, and verify API tests prove SQL text, paths and worker addresses do not leak
- [x] 10.4 Replace panic/request dumps and unstructured stderr output with redacting structured JSON logs across API, worker and renderer, and verify log tests contain no cookie, authorization or secret values
- [x] 10.5 Add internal-only Prometheus metrics for requests, executions, queues, worker membership, database pools, object storage and audit drops, and verify scrape tests expose required series without tenant payloads
- [x] 10.6 Add configured trace-context propagation across API, worker, child execution and renderer calls, and verify integration tests correlate one invoke under a single trace id
- [x] 10.7 Implement dependency-aware `/readyz` for API, worker and renderer, and verify database or object-store failure makes API unready without failing liveness
- [x] 10.8 Fix SIGTERM drain ordering for API, worker and renderer, including audit/key-use flushes before final close, and verify lifecycle tests prove no new placement occurs during termination

## 11. Contract, console, CI and end-to-end integration

- [x] 11.1 Update `api/openapi.yaml` for pagination, admin operations, invitation flows, interrupt token transport, tenant-scoped compatibility parameters where needed and new error shapes, run `make gen`, and verify `make gen-check` passes with route-access coverage
- [x] 11.2 Update the console for quota/suspension errors, invitations, admin tenant controls and any pagination changes, and verify `pnpm -C web typecheck && pnpm -C web lint && pnpm -C web build` passes
- [x] 11.3 Update Python SDK behavior affected by interrupt resume, pagination or error shapes, and verify `make sdk-test` and `make sdk-lint` pass
- [x] 11.4 Add or update Cucumber acceptance scenarios generated from this change where API-observable, and verify `pnpm -C web test:e2e` passes for the affected flows
- [x] 11.5 Extend CI with strict OpenSpec validation, generated-code checks, web checks, PostgreSQL integration, migration lint, `make quint-check`, committed Quint replay tests and race-enabled release tests, and verify the workflow YAML renders and referenced commands exist
- [x] 11.6 Run the release gate for both kind and compose backends with `python3 benchmark/deploy-release.py` and `python3 benchmark/run-release.py`, and verify reports show the required integration and k6 cases passing

## Workflow follow-up

- Archive the change after the project's review requirements are satisfied.
- Verify the archived result with `openspec validate --all --strict && openspec validate --archived --strict`.
