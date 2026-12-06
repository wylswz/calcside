# GCP Public Cloud Readiness: Risk and Capability Gap Assessment

- **Status:** Assessment and gap register (pre-implementation)
- **Date:** 2026-12-06
- **Target service model:** Public, self-serve multi-tenant SaaS (untrusted external users and LLM-generated Starlark code sharing control plane, compute, and database)
- **Preferred GCP stack evaluated:** Cloud Run + Cloud SQL for PostgreSQL (compared against GKE Autopilot and GKE Standard)
- **Related documents:** [execution-routing.md](execution-routing.md), [scalability.md](scalability.md), [api-worker-split.md](api-worker-split.md), [business-scenarios-and-gaps.md](business-scenarios-and-gaps.md)

---

## 1. Executive Summary

Calcside has strong foundations for **single-organization or trusted internal deployments**: capability-gated Starlark execution (`Gate.Invoke`), send-time secret injection and output redaction, content-addressed extensions (`h1:`), centralized RBAC (`service/access`), and an API/worker process split.

However, **Calcside is not safe or operationally ready to launch as a public, self-serve multi-tenant SaaS on GCP in its current state, and cannot run end-to-end on pure Cloud Run + Cloud SQL without major architectural changes.**

### Top P0 Launch Blockers

| ID | Area | Finding | Impact on GCP Public SaaS |
|---|---|---|---|
| **ARCH-01** | Cloud Run Topology | `calcside-worker` requires peer-routable `host:port` ingress (`--advertise-addr`), plain HTTP dialing, strict instance/replica affinity, background sync loops, and stateful child processes. | **Structurally incompatible** with both Cloud Run Services (load-balanced ingress, no container IP dialing) and Cloud Run Worker Pools (no inbound HTTP listener). |
| **SEC-01** | Network / SSRF | `builtin.block_private_network` defaults to `false` and is overridable via `spec.policies: []`; empty `allow_hosts` permits all TCP ports (`1–65535`) and `Metadata-Flavor: Google`. | Any self-serve user with `net` capability can steal the worker's **GCP Service Account token** from `169.254.169.254` and probe internal VPC/Pod/Cloud SQL endpoints. |
| **SEC-02** | Control Plane | `/internal/v1/*` (`nodes/register`, `nodes/prepare`, `ext/tree`) is mounted on the public `:8080` server over plain HTTP with a static shared HMAC key and 60s replay window; every worker receives every tenant's persistent-app code and plaintext secrets. | Public exposure of internal control routes; compromising one worker or `CALCSIDE_WORKER_SHARED_KEY` compromises **all tenants' secrets** across the cluster. |
| **SEC-03** | Memory Isolation | `--exec-memory-limit` is **dead/unwired code** (`node.newEngine`), Helm sets `worker.instanceMemoryMax: 0`, and `GOMEMLIMIT` is unset when cgroups are disabled. | Zero per-instance memory enforcement on Cloud Run and default GKE; a single `"a" * (2 << 30)` Starlark expression OOM-kills the shared worker pod and destroys co-located tenants' sandboxes. |
| **SCALE-01** | App Capacity Ceiling | Persistent scheduler places **one child-process replica of every enabled application on every worker** (`O(apps × workers)`), while worker serving capacity is hard-capped at `128`. | **129 total published applications across all SaaS tenants** saturate 100% of persistent serving capacity on every worker node, regardless of horizontal worker scaling. |
| **SCALE-02** | Cloud SQL Reliability | `gormstore.open()` configures **zero `sql.DB` pool bounds** (`MaxOpenConns=0` unlimited, `MaxIdleConns=2`) and leaves `PreferSimpleProtocol: false`. | Traffic bursts exhaust Cloud SQL `max_connections`; statement caching breaks transaction-mode PgBouncer / Cloud SQL connection pooling. |
| **SCALE-03** | DB Contention & Scans | `ExecutionActivity` loads **all historical `executions` rows into Go RAM** without `GROUP BY`/`LIMIT`; PostgreSQL runs unconditional SQLite dummy `UPDATE`s before `FOR UPDATE` every 5s across all workers; zero table retention/pruning exists. | API OOMs and progressive latency degradation as execution/audit history grows; `O(W × apps)` row-lock contention on `persistent_instances` every 5s. |
| **SCALE-05** | Multi-Replica API | `ArtifactPreviews` caches HTML snapshots in **process-local RAM**; Helm defaults `persistence.enabled: true` (`ReadWriteOnce`) forcing `Recreate` deploys. | `(N-1)/N` HTML preview iframe requests return `404` when `replicaCount > 1`; multi-node GKE rollouts fail with `Multi-Attach error` or incur downtime. |
| **SAAS-01** | Quota Bypass | `MaxInstancesPerUser` and application limits are scoped **per `(workspace_id, user_id)`**, while `POST /api/v1/workspaces` is unlimited (plus an unlocked TOCTOU race in `sandbox.Create`). | Any single self-serve user can create hundreds of workspaces to spawn thousands of worker processes and bypass all per-user caps. |
| **SAAS-02** | Abuse Governance | `users.is_admin` exposes zero admin APIs; no user/workspace suspension flag, global kill-switch, or per-IP/per-tenant rate limiting exists (`BasicLogin` uses a single global 10/min counter). | Operators cannot ban abusive accounts without manual SQL edits, and bots can trivially lock out admin basic login or flood `/exec` and `/invoke`. |

---

## 2. GCP Compute Platform Assessment: Cloud Run vs. GKE

### 2.1 Component Compatibility Matrix

| Platform Option | `calcside` (API) | `calcside-worker` | `calcside-render` | SaaS Verdict |
|---|---|---|---|---|
| **Pure Cloud Run Services + Cloud SQL** | Partial: requires `--no-cpu-throttling`, `--min-instances >= 1`, externalized preview store, and Global External ALB for wildcard preview TLS. | **Incompatible:** no dialable per-instance IP, plain `http://` dialer, LB breaks stateful instance & fenced replica affinity, read-only cgroups, scale-in kills live notebooks. | Viable with `--ingress=internal` and auth/drain fixes. | **Not viable** without re-architecting API↔worker transport and stateful notebooks. |
| **Cloud Run Worker Pools** | N/A (no HTTP ingress). | **Incompatible:** Worker Pools are pull-only with zero inbound TCP/HTTP listener; `calcside-worker` serves `POST /runtime/v1/*` on `:8090`. | **Incompatible:** requires inbound `POST /render`. | **Impossible** unless `runtime.Runtime` is rewritten over a reverse stream or queue. |
| **Hybrid: Cloud Run (API + Render) + GKE (Workers) + Cloud SQL** | Requires Direct VPC Egress to GKE Pod CIDR, `--no-cpu-throttling`, `--min-instances >= 1`. | Runs on GKE StatefulSet advertising Pod/DNS endpoints reachable over VPC. | Runs on internal Cloud Run or GKE. | **Operational complexity outweighs benefits:** keeping CPU always allocated on Cloud Run removes scale-to-zero savings while adding cross-product networking and IAM friction. |
| **Unified GKE Autopilot + Cloud SQL** | Works (`persistence.enabled=false`, `database.driver=postgres`). | Works once Helm chart is fixed for Guaranteed QoS + `node.gke.io/enable-writable-cgroups: "true"`. | Works out of the box with `NetworkPolicy`. | **Viable managed Kubernetes path** once P0 security, multi-replica, and scheduler limits are fixed. |
| **Unified GKE Standard + Cloud SQL** | Works (`persistence.enabled=false`, `database.driver=postgres`). | **Best operational fit today:** full control over node-pool `writableCgroups`, GKE Sandbox (`gvisor`), node sizing, and Cilium/Dataplane V2 egress policies. | Works out of the box. | **Recommended GCP foundation** for multi-tenant SaaS launch. |

### 2.2 Six Structural Incompatibilities with Cloud Run

#### 1. Peer-to-Peer Worker Addressing and Stateful Instance Affinity (`ARCH-01`)
- `calcside-worker` requires `--advertise-addr` (`server/cmd/calcside-worker/internal/config/config.go:55,92-99`), validated strictly as `host:port` with no scheme or path (`server/internal/placement/addr.go:27-72`).
- The API worker router hardcodes plain HTTP (`remote.NewDirect("http://"+addr, ...)` in `server/internal/runtime/worker/router.go:102`) and caches `instanceID -> {nodeID, addr}` (`router.go:46-63`).
- **Cloud Run Services do not expose dialable per-container VPC ingress IPs** (Direct VPC Egress is outbound-only). All inbound requests pass through Google's load balancer across the revision's container pool.
- Calcside requires strict container affinity:
  - **Ephemeral notebooks** hold unserializable Starlark globals, closures, capability gates, and the `/work` VFS inside one child OS process on a specific worker (`server/internal/runtime/subproc/supervisor.go:77`).
  - **Persistent application replicas** enforce a complete `(NodeID, BootID, NodeIncarnation, ReplicaID, Epoch)` fence (`server/internal/runtime/instance/serving.go:237-248`). Landing on another container behind a load-balanced URL fails with `404 not_found` or `409 stale_epoch`, and `Exec`/`Invoke`/`Create`/`Write`/`Delete` never retry (`server/internal/runtime/worker/client.go:25-28`).

#### 2. Cloud Run IAM Proxy vs. Custom Auth Headers (`ARCH-02`)
- **API ↔ Worker HMAC:** `server/internal/runtime/remote/wire.go:25-31,46-67` authenticates with `X-Calcside-Node`, `X-Calcside-Time`, and `X-Calcside-Signature`, without an OIDC `Authorization: Bearer` token. Enabling Cloud Run IAM (`--no-allow-unauthenticated`) causes Google Front End (GFE) to reject internal calls with `401` before reaching the container.
- **API → Render Bearer Collision:** `server/cmd/calcside/internal/render/render.go:74` sends `Authorization: Bearer <CALCSIDE_RENDER_KEY>`. On an IAM-protected Cloud Run service, GFE intercepts `Authorization: Bearer` expecting a Google-signed OIDC ID token and rejects the static key with `401` (unless `X-Serverless-Authorization` OIDC minting is added or network-only ingress is used).
- **`/healthz` Auth Bug:** `GET /healthz` (`server/cmd/calcside/internal/api/impl.go:317-320`) is mounted behind `d.authMiddleware()` (`server/cmd/calcside/internal/api/api.go:95-126,228-230`), which only exempts `/api/v1/auth/config`. Any Google Cloud Uptime Check or IAP proxy forwarding `Authorization: Bearer <OIDC_JWT>` triggers `auth.Service.Resolve` (`auth/auth.go:197-200`), which rejects non-`cs_` bearer tokens with **`401 Unauthorized ("malformed bearer token")`**.

#### 3. Request-Scoped CPU Throttling vs. Background Goroutines (`ARCH-03`)
Cloud Run's default request-based billing throttles CPU to near-zero outside active HTTP requests, stalling **five background loops in `calcside`** and **three in `calcside-worker`**:
- **API (`calcside`):**
  1. `expireLoop` (`server/cmd/calcside/main.go:46-49,91-107`) — 10s instance TTL reaper.
  2. `startServing` (`server/cmd/calcside/serving.go:18-32`) — 5s persistent replica scheduler pass.
  3. `Runs.Start` (`server/cmd/calcside/internal/service/run/dispatch.go:23-83`) — 1s durable interrupt expiry, stale-dispatch recovery, and asynchronous `Prepare` + `Invoke` + `Delete` execution outside HTTP request lifecycles.
  4. `audit.Recorder.writer` (`server/cmd/calcside/internal/audit/audit.go:116-154`) — 1s flush of buffered audit events (`queueSize = 4096`); throttled instances risk losing unflushed events on scale-down.
  5. `auth.keyToucher.loop` (`server/cmd/calcside/internal/auth/touch.go:53-66`) — 60s `api_keys.last_used_at` flush.
- **Worker (`calcside-worker`):**
  1. `nodeagent.Agent.Run` (`server/internal/nodeagent/agent.go:97-98,192-215`) — 5s heartbeat/lease sync (`45s` node TTL, `30s` replica lease). CPU throttling causes node expiry and `/readyz` `503`.
  2. `Agent.replica` (`server/internal/nodeagent/replica.go:27-120`) — asynchronous replica bootstrap and monotonic lease timers.
  3. `Supervisor.StartReaper` (`server/internal/runtime/subproc/supervisor.go:157-172`) — 10s child process reaper.

#### 4. Autoscaling, Ephemeral Node IDs, and Broken `lostAndRestore` Recovery (`ARCH-04`)
- Scaling down a worker terminates live notebook child processes (`maxTTL` default `24h`).
- Without persistent `--node-id` / `--node-id-file`, `calcside-worker` generates `"node-" + randHex(8)` on every start (`server/cmd/calcside-worker/main.go:50-69`), polluting `serving_nodes` and `serving_node_boots` permanently.
- **Notebook Recovery Bug (affects GKE autoscaling as well):** `sandbox/notebook.go:1145,1184,1562` only triggers `lostAndRestore` when `errors.Is(err, runtime.ErrNotFound)`. When a worker pod disappears and its 45s heartbeat expires, `router.nodeAddr` (`worker/router.go:79-90`) returns `fmt.Errorf("remote: node %s not live", nodeID)` (not `ErrNotFound`), while API pods with a cached route in `r.routes` never evict routes on TCP dial/timeout errors (`worker/client.go:182-199`). `sandbox.fail` (`sandbox/sandbox.go:177-178`) converts both into **`400 bad_spec`** leaking internal Go dial errors and worker IPs, leaving the notebook permanently wedged in `running`.

#### 5. `SIGTERM` Drain Races and Shutdown Timeouts (`ARCH-05`)
- **Worker `SIGTERM` Race (kills active invokes and re-attracts traffic for 45s):** On `SIGTERM`, `server/cmd/calcside-worker/main.go:78,88-108` cancels `ctx` for both `srv.Shutdown` (`10s`) and `app.Agent.Run(ctx)` simultaneously:
  1. `Agent.shutdown()` (`nodeagent/agent.go:329-347`) immediately cancels all persistent replicas (`Supervisor.terminate`), **aborting in-flight `Invoke` requests** instead of letting `srv.Shutdown` drain HTTP handlers first.
  2. `Agent.flushReports` (`nodeagent/reports.go:127-150`) calls `SyncNode` to report stopped replicas. `SyncNode` (`service/serving/serving.go:312-315,367-383`) **renews `serving_nodes.heartbeat_until` to `now + 45s`** and runs `s.Reconcile(ctx)` inline — scheduling brand-new `preparing` replicas onto the exiting worker while `Scheduler.Pick` (`scheduler/scheduler.go:99-108`) routes `1/W` of new traffic to the dead pod for up to 45s.
- **Renderer `SIGTERM` Race:** `render/src/server.js:185-191` calls `pool.close()` (`render/src/pool.js:79-91`) concurrently with `server.close()`, immediately terminating worker threads and failing active renders with `503`.
- **API `SIGTERM` vs. Cloud Run 10s Hard Limit:** `server/cmd/calcside/main.go:73` spends up to `10s` in `srv.Shutdown` before `wire_gen.go:187-193` runs `audit.Recorder.Close()` (`10s` budget) and `auth.Service.Close()` (`10s` budget). Cloud Run sends `SIGKILL` 10s after `SIGTERM`, truncating audit and token flushes.
- **Port & Timeout Mismatches:** None of `calcside` (`:8080`), `calcside-worker` (`:8090`), or `calcside-render` (`:8091`) reads Cloud Run's `PORT` env var. Multi-section `RunSections` (`opLeaseTTL >= 7m`, `notebook.go:49-55`) and SSE streaming invokes exceed Cloud Run's default 300s request timeout unless explicitly raised.

#### 6. In-Memory `tmpfs`, Read-Only Cgroups, and Wildcard Preview Domains (`ARCH-06`)
- **Unbounded `tmpfs` usage:** On Cloud Run, writes to `/data/ext-cache`, `/cache/ext`, and `/tmp/cs-inst-*` consume container memory; neither `ext` nor `extcache` implements size caps or LRU eviction.
- **No cgroup v2 delegation:** Cloud Run Gen1 (gVisor) lacks unified cgroups (`cgroup_linux.go:36`); Gen2 mounts `/sys/fs/cgroup` read-only and forbids privileged containers, so `Supervisor` runs all children uncapped.
- **Wildcard preview TLS:** HTML previews use random 40-hex subdomains (`<id>.preview.example.net`, `api/artifact_previews.go:127`) on a separate eTLD+1 (`artifact/artifact.go:88-100`). Cloud Run native domain mappings do not support wildcard certificates; GCP Global External Application Load Balancer + Certificate Manager (DNS-01 authorization) is required.

### 2.3 Recommended GCP Reference Architecture

```
Internet Clients / Agents / Browsers
  │
  ▼
Google Cloud Armor (WAF, per-IP rate limiting, DDoS protection)
  │
  ▼
Global External Application Load Balancer + Certificate Manager
  ├── calcside.example.com          (Console, REST API, OAuth, MCP — NEVER /internal/v1/*)
  └── *.calcside-preview.net        (Wildcard DNS-01 TLS cert for isolated HTML previews)
  │
  ▼
GKE Standard (or Autopilot) Cluster — VPC-Native, Workload Identity, Dataplane V2
  ├── Deployment: calcside (API, stateless, replicaCount >= 2, persistence.enabled=false)
  │     ├── Public port :8080  (Ingress backend)
  │     └── Internal port :8081 (/internal/v1/* — cluster-only NetworkPolicy)
  ├── Deployment: calcside-render (stateless, ingress from API only, zero egress)
  └── StatefulSet: calcside-worker (dedicated node pool, egress NetworkPolicy blocking
        169.254.169.254 & RFC1918, Guaranteed QoS + writable cgroups OR gVisor Sandbox)
  │
  ├──► Cloud SQL for PostgreSQL (Private IP, HA regional, PgBouncer / managed pooling)
  ├──► Memorystore for Redis or PostgreSQL table (shared short-TTL ArtifactPreviews)
  ├──► Cloud KMS + Secret Manager (KEK wrapping per-workspace DEKs; runtime secrets)
  └──► Artifact Registry + Cloud Logging / Cloud Monitoring / Cloud Trace
```

> **If serverless execution (Cloud Run / ephemeral microVMs) remains a long-term goal:**
> Decouple `runtime.Runtime` from peer-dialed stateful workers: (1) split stateless `Application.Invoke` from stateful `Instance` REPLs so stateless invokes can execute on autoscaled HTTP/Cloud Run workers carrying the signed release bundle per request (or cached by digest), and (2) either back stateful `Instance` sessions with externalized VFS (`openspec/changes/pluggable-instance-vfs` on GCS) or route them via a session-aware gateway / GKE Sandbox pool.

---

## 3. Multi-Tenant Security & Sandbox Isolation Risks

### SEC-01 (`P0 / Critical`): SSRF Protection Is Opt-In, User-Overridable, and Port-Unrestricted
- **Code locations:**
  - `server/internal/runtime/policies.go:11-17,28-39` — `BlockPrivateNetworkPolicy` (`"builtin.block_private_network"`) sets `Default: false`; `EffectivePolicies` returns `[]` when `spec.policies` is omitted or `[]`.
  - `server/internal/capability/net/net.go:69-74,606` — `allowPrivate` is `true` unless the instance's effective policies include `builtin.block_private_network`.
  - `server/internal/capability/net/net.go:121-123` — When `allow_hosts` is empty (`"capabilities": {"net": {}}`), `authorize()` returns immediately, **bypassing the port `80`/`443` restriction** enforced by `hostmatch.Rule.Matches` (`server/internal/hostmatch/hostmatch.go:75-83`).
  - `server/internal/capability/net/net.go:627-632` — `forbiddenHeaders` does **not** block `Metadata-Flavor` or `X-Google-Metadata-Request`.
  - `contrib/llm-openai-compat/0.1.0/main.star:5-9,35` — Allows workspace editors to configure arbitrary internal `base_url` endpoints and reflects up to 800 bytes of non-2xx error bodies.
  - `charts/calcside/templates/` — No egress `NetworkPolicy` exists for `calcside-worker`.
- **Exploitability on GCP:**
  1. Any self-serve user creating an instance or application with `{"capabilities": {"net": {}}}` (and default or empty `policies: []`) can issue `net.get("http://169.254.169.254/computeMetadata/v1/instance/service-accounts/default/token", headers={"Metadata-Flavor": "Google"})` to steal the worker's GCP IAM access token, project metadata, or OIDC identity tokens.
  2. Empty `allow_hosts` permits arbitrary TCP ports (`:5432` Cloud SQL, `:8090` sibling workers, `:8080` API, `:10250` kubelet, `:25` outbound SMTP).
  3. **Global `--policy-dir` Rego rules cannot mitigate this:** Rego sees only the initial URL hostname string (`net.go:768-780`), never DNS-resolved IPs (bypassed via `169.254.169.254.nip.io` or DNS rebinding), and HTTP `302` redirects (`CheckRedirect` in `net.go:252-282`) re-run `c.authorize()` without re-invoking `Gate.Invoke` Rego hooks.
  4. Even when `builtin.block_private_network` *is* active, `blockedCIDRs` (`net.go:134-151`) omits GCP Private Google Access / Restricted VIPs (`199.36.153.4/30`, `199.36.153.8/30`), RFC 8215 NAT64 (`64:ff9b:1::/48`), and Teredo (`2001::/32`), and still allows all TCP ports (`1–65535`) on public IPs when `allow_hosts` is empty.
- **Remediation:**
  - Add a mandatory server/worker enforcement flag (`--enforce-block-private-network=true` by default in non-dev mode) that forces `allowPrivate = false` regardless of `spec.policies`, and flip `BlockPrivateNetworkPolicy.Default` to `true`.
  - Restrict empty `allow_hosts` to ports `80` and `443` (`net.go:121-123`), unconditionally forbid `metadata-flavor` and `x-google-metadata-request` headers, and add GCP Private Google Access VIPs and special IPv6 ranges to `blockedCIDRs`.
  - Enable **GKE Workload Identity** (which activates Metadata Concealment) with a zero-privilege GCP Service Account on workers, and ship a strict worker egress `NetworkPolicy` blocking `169.254.169.254/32` and cluster/VPC CIDRs (allowing only DNS and the API internal callback port).

### SEC-02 (`P0 / Critical`): Publicly Exposed `/internal/v1/*` & Cluster-Wide Shared Key Blast Radius
- **Code locations:**
  - `server/cmd/calcside/providers.go:292` — Mounts `/internal/v1/` (`GET /internal/v1/ext/tree`, `POST /internal/v1/nodes/register`, `POST /internal/v1/nodes/sync`, `POST /internal/v1/nodes/prepare`) on the **same `:8080` HTTP mux** exposed publicly via `charts/calcside/templates/ingress.yaml:29-35`.
  - `server/internal/runtime/remote/wire.go:31,53-67` — Uses plain HTTP (`worker/router.go:102`) signed with a single static `CALCSIDE_WORKER_SHARED_KEY` and a `±60s` replay window without nonce deduplication.
  - `server/cmd/calcside/internal/service/serving/serving.go:528-578` — `PrepareReplica` distributes **every tenant's published application source code and decrypted vault secrets** to every registered worker.
- **Risk:** While child `__instance` processes do *not* receive `CALCSIDE_WORKER_SHARED_KEY` (`subproc/supervisor.go:574-592` strips it and mints a random per-child key), any compromise of a `calcside-worker` parent process or leak of `CALCSIDE_WORKER_SHARED_KEY` lets an attacker call `POST /internal/v1/nodes/register` from the public internet with an external `host:port` (`placement/addr.go` checks syntax only) and immediately pull **all tenants' plaintext secrets** via `/internal/v1/nodes/prepare` as well as intercept live `Create`/`Exec` traffic.
- **Remediation:**
  - Bind `/internal/v1/*` on a separate internal listener port (`:8081`) never exposed on public Ingress / Cloud Load Balancing.
  - Enforce mTLS (or per-node short-lived credentials + replay cache) on API↔worker RPCs, restrict `advertise-addr` to configured worker Pod/VPC CIDRs, and replace all-worker secret replication with bounded `K`-replica placement (see `SCALE-01`).

### SEC-03 (`P0 / High`): Dead `--exec-memory-limit`, Disabled Worker Cgroups, and Cross-Tenant OOM DoS
- **Code locations:**
  - `server/internal/node/node.go:37,67-69` & `server/internal/engine/engine.go:427,450-469` — `Config.ExecMemoryLimit` (`--exec-memory-limit`) is parsed in CLI/Helm (`charts/calcside/values.yaml:152`) **and never passed to `engine.New`**. `Engine.memLimit` has no setter and stays `0` permanently; `e.watchdog()` never runs. (`charts/calcside/README.md:148-150` inaccurately states that `limits.execMemoryLimit` still protects pods when cgroups are off.)
  - `charts/calcside/values.yaml:162,171-186,189-195` & `docker/worker-entrypoint.sh:14-46` — `worker.instanceMemoryMax` defaults to `0`. Even if set nonzero on GKE with `node.gke.io/enable-writable-cgroups: "true"`, cgroup setup fails for three reasons in the chart: (1) `runAsNonRoot: true` / `runAsUser: 10001` causes `worker-entrypoint.sh:14` to exit immediately, (2) `capabilities.drop: [ALL]` strips `CHOWN`/`SETUID`/`SETGID` needed by `worker-entrypoint.sh`, and (3) worker resources are Burstable (`requests != limits`, no `limits.cpu`), violating GKE's Guaranteed QoS requirement for writable cgroups.
  - `server/internal/runtime/subproc/supervisor.go:304-307` — Sets `GOMEMLIMIT` on child processes **only when `s.cg != nil`**.
  - `server/internal/runtime/subproc/cgroup_linux.go:105` — Sets `memory.max` and `memory.swap.max = 0`, **but sets neither `cpu.max` nor `pids.max`**. Without `limits.cpu` in Helm, Go 1.26 initializes `GOMAXPROCS` in every child process to the full host node vCPU count.
- **Risk:** One Starlark statement (`"a" * (2 << 30)`) uses 1 step and allocates 2 GiB, triggering the Linux OOM-killer on the `2Gi` worker container and crashing **every co-located tenant's live notebooks and in-flight application invokes**. Note also that `instanceMemoryMax`'s CLI default (`64 MiB`) is smaller than the default `fs` in-memory VFS quota (`64 MiB`, server max `256 MiB` in `capability/fs/fs.go:34,462`), so enabling cgroups without co-tuning `instanceMemoryMax >= fs_quota + ~128 MiB` OOMs valid VFS workloads.
- **Remediation:**
  - Remove or wire `ExecMemoryLimit`, always inject `GOMEMLIMIT` into child processes even when cgroups are unavailable, and fix the Helm worker template to support GKE Guaranteed QoS + `node.gke.io/enable-writable-cgroups: "true"` (or a root init/entrypoint drop with minimal capabilities), adding `cpu.max`, `pids.max`, and explicit `GOMAXPROCS=1` per child.

### SEC-04 (`P1 / High`): Single-UID Userspace-Only Sandbox Between Co-Located Tenants
- **Code locations:**
  - `server/internal/runtime/subproc/supervisor.go:279-325,574-592`
  - `docker/Dockerfile:36,48`, `charts/calcside/values.yaml:170-180`
- **Risk:** Supervisor and all tenant `__instance` child processes run as identical UID/GID `10001` in a shared PID, mount, IPC, and network namespace with no `chroot`/`pivot_root`, Landlock, or strict seccomp filter. Tenant isolation relies 100% on memory/type safety in Go, `starlark-go`, `opa`, and `esbuild` (which parses untrusted JS/CSS inside the child during HTML `Export`). Any native code execution escape as UID `10001` exposes `/proc/<supervisor_pid>/environ` (`CALCSIDE_WORKER_SHARED_KEY`), sibling `/proc/<pid>/*` memory, `/tmp/cs-inst-*/s` sockets, and `/cache/ext`. Furthermore, `instanceEnvironment` (`supervisor.go:574-592`) uses a 5-variable denylist instead of an allowlist, leaking `KUBERNETES_SERVICE_HOST` and any `worker.extraEnv` values to children.
- **Remediation:**
  - Replace `instanceEnvironment` with a strict allowlist (`PATH`, `TMPDIR`, `GOMEMLIMIT`, `GOMAXPROCS`, `TZ`, `SSL_CERT_FILE`).
  - Run `calcside-worker` pods under **GKE Sandbox (`runtimeClassName: gvisor`)** (note: gVisor does not delegate writable sub-cgroups inside the pod, so combine gVisor with smaller low-density worker pods + wired `GOMEMLIMIT`/engine heap caps, or isolate high-risk workloads into per-sandbox pods/microVMs). Within standard Linux workers, isolate children with unprivileged user/mount/PID namespaces (`SysProcAttr`).

### SEC-05 (`P1 / High`): Auth, Session, Proxy, HTTP Timeout & Rate-Limiting Gaps
- **Insecure Cookie Default (`config/config.go:81`, `values.yaml:114`):** `CookieSecure` defaults to `false` and is not auto-enabled when `ConsoleOrigin` starts with `https://`. Behind TLS-terminating GCP load balancers, omitting `CALCSIDE_COOKIE_SECURE=true` exposes 7-day `cs_session` cookies over HTTP.
- **Google OIDC Email Recycling Bug (`gormstore/gormstore.go:445-468`):** `UpsertUserByEmail` matches accounts by mutable `email` and **overwrites `GoogleSub`**. If a Google Workspace domain recycles `alice@company.com` to a new employee (distinct OIDC `sub`), the new user inherits the prior user's `usr_*` identity, personal workspace, and secrets.
- **Global Admin Basic-Login Lockout (`auth/basic.go:86-97,110-114`):** `BasicLogin` enforces `10 attempts / minute` via a **single process-wide counter shared across all IPs**. Any internet scanner sending 1 request every 6s permanently locks out legitimate admin logins with `429`, while `N` API replicas allow `10 × N` brute-force guesses/min.
- **Zero API / Exec / MCP Rate Limiting & Slowloris Exposure:**
  - `server/cmd/calcside/providers.go:309` constructs `&http.Server{Addr: ..., Handler: mux}` with **zero `ReadHeaderTimeout`, `ReadTimeout`, `WriteTimeout`, or `IdleTimeout`**, and `worker/client.go:53` uses `&http.Client{}` with no dial/response-header timeouts.
  - Zero per-IP, per-user, or per-API-key rate limits exist on `/auth/google/*`, `POST /api/v1/instances`, `/exec`, `/invoke`, SSE streams, `/mcp`, or `POST /api/v1/policies/validate` (synchronous OPA Rego compilation on API CPU).
  - Gin `SetTrustedProxies` is unconfigured, and client IPs are recorded in neither HTTP logs nor `audit_events`.
- **CSRF & Token Hygiene (`api/api.go:103-111,233-238`):**
  - `POST /auth/logout` uses `resolveOnly()` without `CSRFHeaderOK` (cross-site forced logout) and `/auth/*` lacks `MaxBytesReader`.
  - `POST /api/v1/interrupts/:id/resume?token=cs_...` accepts live bearer keys in the URL query string, leaking tokens into GCP Cloud Load Balancing and Cloud Run request logs.
- **User Enumeration & Non-Consensual Workspace Addition (`service/workspace/workspace.go:170-198,312-341`):** `AddMember` and `PutShare` distinguish `404 "no user with that email"` from `201 {user_id, email, name, role}`, allowing any user to enumerate registered customer emails/names and force-add strangers to workspaces without an invite/accept flow.

### SEC-06 (`P1 / Medium`): Static Vault Key, Missing KMS Envelope Encryption & Broad Secret Scope
- **Single Static AES Key (`vaultcipher/cipher.go:18-57`):** `CALCSIDE_SECRET_KEY` encrypts `secrets`, `runs.output`, and `interrupts.{context,event}` as unversioned `nonce || ciphertext || tag`. There is no key ID header, no rotation mechanism, and no **GCP Cloud KMS** envelope encryption (e.g., per-workspace DEKs wrapped by a KMS KEK); losing or rotating the key breaks all stored secrets and historical run payloads. Vault AAD (`service/vault/vault.go:86,115`) binds `userID + "/" + name` rather than `workspaceID + "/" + secretID`.
- **Unrestricted Secret Domains by Default (`service/vault/vault.go:90-92`):** Omitting `allowed_domains` creates a secret with `[]` (injectable into **any** outbound host). Under prompt injection in an instance with `net: {}`, Starlark code can exfiltrate `{{secrets.API_KEY}}` to an attacker host.
- **Workspace-Wide LLM Secret Bundling (`service/sandbox/sandbox.go:343-368`):** `resolveLLMProviders` injects **every** workspace LLM provider secret into any instance/application enabling the `llm` capability, rather than scoping to explicitly referenced providers.

---

## 4. Scalability, Multi-Replica & Cloud SQL Risks

### SCALE-01 (`P0`): Hard 128-Application Cluster Ceiling (`O(apps × workers)` Full Mesh)
- **Code locations:**
  - `server/cmd/calcside/internal/scheduler/scheduler.go:144-146,248-315`
  - `server/cmd/calcside-worker/providers.go:138-141`
  - `server/cmd/calcside/internal/service/serving/serving.go:32`
  - `server/cmd/calcside/internal/gormstore/migrations/postgres/20261027160000_serving_foundation.sql:40` (`CHECK (capacity >= 0 AND capacity <= 128)`)
- **Impact:** Every enabled persistent application claims one prepared `calcside-worker __instance` subprocess on **every** live worker. At `P` published apps across all SaaS tenants and `W` workers:
  1. Total cluster capacity for persistent applications is fixed at **`P <= 128`** (`(128 × W) / W = 128`). Once SaaS customers collectively publish 129 applications, every worker hits `128/128` capacity and **adding more workers adds zero capacity** because existing 128 apps immediately replicate onto every new worker.
  2. Idle memory scales as `P × W` OS processes (`100 apps × 20 workers = 2,000 idle Go processes`, ~2–3 GiB baseline RSS per worker pod before any user notebooks run), and persistent replicas compete with ephemeral notebooks for `Supervisor.MaxInstances` (`subproc/serving.go:54`).
- **Remediation:** Replace full-mesh broadcast with **bounded `K`-replica placement** (e.g., `min_replicas = 1..2` or scale-to-zero / on-demand activation for idle free-tier apps, scaling up per-app replica count based on queue depth or plan tier) and remove or raise the `128` schema check once sharded.

### SCALE-02 (`P0`): Unconfigured `sql.DB` Pool & PgBouncer / DSN Conflicts on Cloud SQL
- **Code locations:** `server/cmd/calcside/internal/gormstore/gormstore.go:46-74`, `charts/calcside/templates/api-deployment.yaml:61-69,93-101`
- **Gaps:**
  1. **Zero pool limits:** `gormstore.open()` never sets `SetMaxOpenConns`, `SetMaxIdleConns`, `SetConnMaxLifetime`, or `SetConnMaxIdleTime`. Go's defaults (`MaxOpenConns = 0` unlimited, `MaxIdleConns = 2`, infinite lifetime) cause connection churn under concurrency, exhaust Cloud SQL `max_connections` during multi-pod bursts, and retain dead connections across Cloud SQL HA failovers.
  2. **PgBouncer statement-cache failure:** `gormpostgres.Open(dsn)` defaults `PreferSimpleProtocol: false` (`pgx` statement cache), failing behind transaction-mode PgBouncer or Cloud SQL Enterprise Plus connection pooling unless `default_query_exec_mode=simple_protocol` is configured.
  3. **Shared Migration vs. App DSN:** Both the `migrate` initContainer (`ATLAS_DB_URL`) and API container (`CALCSIDE_DSN`) read the same Secret key. Atlas requires a **direct/session-mode** connection for `pg_advisory_lock` and strict URL-encoded `postgres://` syntax (critical when using `/cloudsql/PROJECT:REGION:INSTANCE` Unix sockets containing colons), whereas the API tier benefits from transaction-mode pooled connections.

### SCALE-03 (`P0`): PostgreSQL Lock Contention, N+1 Queries & Full-History Memory Scans
- **`ExecutionActivity` Full-Table RAM Load (`gormstore/gormstore.go:721-744,1429-1468`):** `ListInstances` has no `LIMIT`/pagination, and `ExecutionActivity` executes `SELECT instance_id, status, error_type, created_at FROM executions WHERE instance_id IN ? ORDER BY created_at DESC` (**no `GROUP BY`, no `LIMIT`**) to aggregate in Go memory on every `GET /api/v1/instances` console poll. A workspace with 100k historical executions loads 100k rows into API heap per poll.
- **Unconditional SQLite Dummy `UPDATE`s on PostgreSQL:** While `LockWorkspace` (`gormstore.go:1922`) checks `if d.g.Dialector.Name() == "sqlite"`, lock helpers in `gormstore/serving.go:299,362,465,477`, `run.go:181,193,205`, `application.go:152,204,273,483,603`, and `module.go:187,230,300,386` unconditionally execute `UPDATE ... SET col = col` before `SELECT ... FOR UPDATE` on PostgreSQL, doubling write WAL and MVCC dead-tuple churn.
- **`SyncNode` Heartbeat Storm (`service/serving/serving.go:278-432`):** Every 5s, each worker triggers `4 × R` N+1 `SELECT`s, an inline `s.Reconcile(ctx)` pass, and `R` separate 6-statement `RenewServingReplica` `FOR UPDATE` transactions locking both `serving_nodes` and `persistent_instances`. At `W = 20` workers and `R = 100` apps, **idle heartbeats alone generate ~4,000 SQL queries/sec and ~400 `FOR UPDATE` write transactions/sec** serializing on the same 100 `persistent_instances` rows.
- **Other Hot-Path Multipliers:**
  - `InsertAuditEvents` (`gormstore.go:1403-1424`) and `InsertServingAuditEvents` (`serving.go:869-890`) issue 100 single-row `INSERT`s in a loop instead of one multi-row batch `INSERT`, while `audit.Record` (`audit/audit.go:55`) runs uncached `GetInstance` lookups on the request goroutine.
  - Every authenticated HTTP request performs **3 uncached sequential DB reads** (`GetAPIKeyByHash`/`GetSession` → `GetUser` → `GetMember` in `auth/auth.go:196-232`, `access/access.go:53-59`).
  - `Runs.Start` (`service/run/run.go:30-31,155-179`) polls 3 queries every `1s × API_replicas` and inserts **4 `api_keys` + 4 `interrupts` rows before every step** of any interrupt-capable run.
  - `module.Service.List` (`service/module/crud.go:73-80`) fetches all `module_versions` (with full `Files` JSON) in an N+1 loop.

### SCALE-04 (`P0`): Unbounded Table Growth, Missing Retention & Schema/Index Defects
- **Zero Retention or Partitioning:** None of the high-churn tables are ever pruned, archived, or partitioned:
  - `executions` (up to 256 KiB `code` + 64 KiB `output` + Vega-Lite `displays` JSON per exec)
  - `audit_events` (2 rows per gated capability call; needs PostgreSQL `RANGE (ts)` partitioning + TTL/export)
  - `instances` & `notebook_sections` (`SettleInstance` only flips `status = 'deleted'|'expired'`; `Module.RunDebug` in `service/module/debug.go:219-229` creates and soft-deletes a DB instance on every debug run)
  - `serving_replicas`, `serving_node_boots`, `runs`, `run_steps`, `interrupts`, step-bound `api_keys`, and `workspace_changes`
  - `sessions`: `DeleteExpiredSessions` (`gormstore.go:668-670`) exists on `Store` **and is never called in production**.
- **PostgreSQL Schema & Index Defects (`migrations/postgres/`):**
  - **`application_releases` lacks a `PRIMARY KEY`** (`20261103152827_application_releases.sql:1-10`; only `UNIQUE (application_id, seq)`), breaking `UPDATE`/`DELETE` under Cloud SQL logical replication, read-replica promotion workflows, or Datastream (`REPLICA IDENTITY DEFAULT`).
  - **Missing indexes:** `instances` lacks `(status, expires_at)` (causing `expireLoop` `ListExpiredInstances` at `gormstore.go:746-756` to sequentially scan all historical rows every 10s per API replica); `sessions` has **zero secondary indexes** (full scan on `user_id` during password change and `expires_at` cleanup); `runs` lacks `(workspace_id, created_at DESC, id DESC)`; `audit_events` lacks `(exec_id)` and orders `idx_audit_user_ts` as `(ts, user_id)` instead of `(user_id, ts DESC)`; `ListPersistentInstances` (`gormstore/serving.go:278`) omits `WHERE enabled = true`.

### SCALE-05 (`P0`): Multi-Replica API State & Helm Chart Deployment Traps
- **Pod-Local `ArtifactPreviews` (`api/artifact_previews.go:46-48,123,188`):** Preview snapshots live in an in-memory Go `map` (capped globally at `128` items / `32 MiB` / `4` concurrent export slots per pod). Behind a multi-replica API Deployment, `POST .../artifacts/preview` writes to Pod A while the browser's `GET https://<id>.preview...` hits Pod B → **`404 preview unavailable`**. Store short-TTL (`120s`) encrypted preview blobs in PostgreSQL or Memorystore.
- **Helm `ReadWriteOnce` PVC Trap (`charts/calcside/values.yaml:62-69`, `api-deployment.yaml:12-18`):** `persistence.enabled` defaults to `true` (`ReadWriteOnce`), which silently forces `strategy: Recreate` (downtime on every deploy) and fails with `Multi-Attach error` when `replicaCount > 1` across GKE nodes — even when `database.driver=postgres`. Bake global policies and `/opt/calcside/contrib` into the image (or mount a `ConfigMap`), set `persistence.enabled: false`, use `emptyDir: {sizeLimit: 2Gi}` with LRU eviction for `ext-cache`, and fail `calcside.validate` when `replicaCount > 1` with RWO persistence.
- **Worker Pod-IP Route Poisoning (`charts/calcside/templates/worker-statefulset.yaml:82-87`):** Workers advertise `[$(CALCSIDE_POD_IP)]:8090` instead of StatefulSet headless DNS (`$(CALCSIDE_NODE_ID).<svc>-worker:8090`), and `worker/client.go:195-199` never invalidates cached routes on dial errors when a restarted pod gets a new IP.

---

## 5. Observability, SRE & CI/CD Gaps

### OPS-01 (`P0 / P1`): Plain-Text Stderr Logs & Public 500 Error Leakage
- **Unstructured `stderr` Logging (`cmd/calcside/main.go`, `cmd/calcside-worker/main.go`, `render/src/server.js`):** Neither binary configures `slog.NewJSONHandler` or maps `slog` levels to GCP Cloud Logging fields (`severity` with `WARNING` instead of `WARN`, `logging.googleapis.com/trace`). On GKE, unstructured lines written to `stderr` are classified as `ERROR` in Cloud Logging, turning every `INFO` HTTP request log into an error entry.
- **Internal 500 Details Exposed to Clients While Unlogged Server-Side (`service/errors.go:46-50`, `api/errors.go:43-49`, `api/api.go:82-89,220-225`):** `service.Internal(err)` returns raw `err.Error()` in public `500` JSON responses (leaking SQL errors, internal worker Pod IPs, and file paths), whereas `requestLogger()` logs only `method`, `path`, `status`, and `dur_ms` — omitting the underlying `err`, `request_id`, `user_id`, and `workspace_id`. Several background loops (`serving.go:24`, `nodeagent/agent.go:184,207`) also drop `err` from warning/error logs.
- **Session Cookie Dump on Panic (`api/api.go:209`, `remote/server.go:27`):** Default `gin.Recovery()` calls `httputil.DumpRequest` on panics, writing raw `Cookie: cs_session=...` headers to stderr.

### OPS-02 (`P1`): Missing Metrics, Distributed Tracing, API `/readyz`, and Non-Lossy Audit
- **Zero Metrics:** No Prometheus `/metrics` or OpenTelemetry metrics exist anywhere in `server/` or `render/`. SREs have no visibility into active sandboxes, cgroup OOM kills, Starlark step consumption, queue depth, worker heartbeat lag, DB connection pool utilization, or dropped audit events.
- **Zero Distributed Tracing:** No `X-Cloud-Trace-Context` or W3C `traceparent` propagation across API → Worker → Child `__instance` → `render` / external HTTP.
- **Incomplete API Health Probes (`api/impl.go:317-320`, `api-deployment.yaml:199-205`):** API implements only `/healthz` returning static `200 {"ok": true}` without checking PostgreSQL connectivity, worker availability, or `SIGTERM` draining state (no `/readyz` endpoint; no `PodDisruptionBudget` or `HorizontalPodAutoscaler` in the Helm chart).
- **Silent Audit Loss Under Load (`audit/audit.go:112`):** When the 4,096-entry in-memory audit channel fills, capability audit events are silently dropped with a warning log.

### OPS-03 (`P1`): Migration Stampedes, Non-Zero-Downtime DDL, Supply Chain & CI Gaps
- **`initContainer` Migration Stampede (`api-deployment.yaml:48-77`):** Running `atlas migrate apply` inside every API pod's `initContainers` causes HPA scale-out pods to contend on Cloud SQL connections and `pg_advisory_lock`. Run migrations once per release as a pre-deploy **Kubernetes Job** (or Cloud Run Job) and set `migrations.enabled: false` on API pods.
- **Destructive Migrations Break Rolling Updates (`migrations/postgres/`):** Historical migrations use `DROP COLUMN`, `RENAME COLUMN`, and non-concurrent `CREATE INDEX`, which break `v(N-1)` API pods during `RollingUpdate` traffic overlap and hold write locks on PostgreSQL tables. Enforce expand-and-contract rules via `atlas migrate lint` in CI.
- **Missing Frontend & Contract Checks in CI (`.github/workflows/ci.yml`):** GitHub Actions CI does **not** run `make gen-check`, `pnpm -C web typecheck && pnpm -C web lint && pnpm -C web test && pnpm -C web build`, `pnpm -C web test:e2e`, or `openspec validate --all --strict`, and `release.yml:44` runs `go test` without `-race`.
- **Container Registry & Signing (`.github/workflows/release.yml`):** Images publish only to `ghcr.io`. Production GCP deployments should mirror or publish to regional **GCP Artifact Registry** via GitHub OIDC Workload Identity Federation (avoiding external pull rate limits during node scale-out) and enable Artifact Analysis + Binary Authorization / Cosign verification.

---

## 6. Commercial SaaS Product & Governance Capability Gaps

### SAAS-01 (`P0`): Quota Bypass, Unclamped Resources & Noisy-Neighbor Starvation
- **Per-Workspace Quota Multiplication (`sandbox/sandbox.go:532-545`, `application/crud.go:165-173`, `workspace/workspace.go:27-45`):** Both `maxInstancesPerUser` (`10`) and application count limits filter by `(workspace_id, user_id)`, while `workspace.Create` enforces **no limit on workspaces per user**. A single user can script workspace creation to multiply sandbox and application quotas without bound.
- **Unlocked TOCTOU Race (`sandbox/sandbox.go:486-530`):** `checkUserLimit` runs an unlocked `SELECT` and spawns the remote worker process *before* inserting the `instances` row, allowing concurrent `POST /api/v1/instances` bursts to exceed `maxInstancesPerUser`.
- **Unclamped VFS File Count (`capability/fs/fs.go:91-112,465-468`):** `fs.Validate` clamps `quota_bytes` (`<= 256 MiB`) but **never clamps `cfg.MaxFiles`** (and `mkdirAllLocked` creates directory map entries without counting toward `files` or `bytes`), allowing heap exhaustion via millions of empty files/directories.
- **Uncapped Network Egress & Unbounded Workspace Entities:** `net` caps single-response size (`32 MiB`) and timeout (`5m`), but has **zero cap on requests-per-exec, request body upload bytes, or cumulative outbound egress bytes per tenant/month** (unbilled GCP internet egress + outbound DDoS amplification). Counts of API keys, secrets, policies, modules, releases, and LLM providers per workspace are also uncapped.
- **Global Shared Execution Pools:** `Supervisor.sem` (`64` execs/worker), `application.Service.testSlots` (`8` draft tests/API pod), `ArtifactPreviews.slots` (`4` exports/API pod), and `render` (`2` threads) have zero per-tenant fairness or concurrency caps — one tenant can saturate an entire pod's slots with 5-minute runs.

### SAAS-02 (`P0`): Missing Tenant Suspension, Admin Control Plane & Signup Controls
- **No Abuse Kill-Switch:** Neither `users` nor `workspaces` has a `suspended_at` / `status` field. `users.is_admin` (`api/impl.go:335`) has **zero backing admin endpoints** to inspect tenants, suspend an abusive user/workspace, revoke keys/sessions, or terminate active instances and persistent replicas.
- **Unrestricted Self-Serve Provisioning (`auth/google.go:159-183`):** When `GoogleAllowedDomains` is empty, any Google account immediately receives full `net`, `ext`, and persistent-app capabilities with no email blocklist, waitlist/invite gate, captcha, or progressive trust tier (e.g., restricting outbound `net` or background apps on unverified free accounts).

### SAAS-03 (`P1`): Missing Plan Tiers, Entitlements & Usage Metering / Billing
- **Static Process-Wide Quotas:** All limits in `config/config.go` apply uniformly via CLI flags; there is no database-backed plan/entitlement model (`free`, `pro`, `team`, `enterprise`) overriding instance TTL, memory, concurrency, persistent replicas, or network access per workspace.
- **No Durable Usage Ledger:** Calcside records execution duration and Starlark steps on individual `executions` rows, but lacks an immutable, append-only **metering ledger** aggregating billable dimensions per workspace (sandbox wall-clock/memory-seconds, persistent replica hours, invoke count/CPU-ms, outbound network bytes, chart renders) that survives `executions`/`runs` table retention pruning and covers `Application.Test` / `Module.RunDebug` runs. No Stripe or Cloud Marketplace billing hooks exist.

### SAAS-04 (`P1`): Data Lifecycle, GDPR Erasure & Enterprise Compliance
- **Incomplete Deletion (`workspace/workspace.go:84-154`):** There is no `DeleteUser` API or store method; personal workspaces explicitly forbid deletion; and `DeleteWorkspace` leaves behind rows across `modules`, `module_versions`, `llm_providers`, soft-deleted `applications`, `application_releases`, `serving_releases`, `persistent_instances`, `instances`, `notebook_sections`, `executions`, `runs` (encrypted outputs), `interrupts`, `audit_events`, and `workspace_changes` — preventing GDPR/CCPA Right-to-Erasure compliance.
- **Enterprise Readiness:** Missing customer-facing streaming audit export (SIEM / GCS / BigQuery sink), Terms-of-Service acceptance tracking, and graceful worker cordon/drain mode for zero-disruption node maintenance.

---

## 7. Prioritized Launch Roadmap

### Phase 1: P0 Security, Stability & Multi-Replica Gate (Must Complete Before Public Traffic)
1. **Target unified GKE (Standard or Autopilot) + Cloud SQL + Global External ALB + Cloud Armor** rather than pure Cloud Run for `calcside-worker`.
2. **Lock down SSRF (`SEC-01`):** Enforce `builtin.block_private_network` unconditionally on the server/worker, restrict empty `allow_hosts` to ports `80`/`443`, block `Metadata-Flavor` headers and Private Google Access VIPs, enable GKE Workload Identity, and add a worker egress `NetworkPolicy`.
3. **Isolate `/internal/v1/*` (`SEC-02`):** Move internal worker/node callbacks off `:8080` onto a cluster-only `:8081` listener with replay nonces / mTLS and CIDR validation on `advertise-addr`.
4. **Enforce per-instance memory & CPU bounds (`SEC-03`):** Always set child `GOMEMLIMIT` + `GOMAXPROCS=1`, wire or remove dead `ExecMemoryLimit`, and fix Helm worker pod security/QoS settings so GKE `enable-writable-cgroups` (with `memory.max`, `cpu.max`, `pids.max`) or GKE Sandbox (`gvisor`) actually enforces isolation.
5. **Remove the 128-app cluster wall (`SCALE-01`):** Change persistent scheduling from all-workers broadcast to bounded `K`-replica placement (or on-demand activation), and batch `SyncNode` lease renewals without SQLite dummy `UPDATE`s on PostgreSQL (`SCALE-03`).
6. **Fix Cloud SQL pooling, hot scans & retention (`SCALE-02`, `SCALE-03`, `SCALE-04`):** Configure `sql.DB` pool flags + `PreferSimpleProtocol`, rewrite `ExecutionActivity` as a bounded SQL aggregate, add missing indexes + `application_releases` PK, wire `DeleteExpiredSessions` + TTL pruning jobs, and decouple Atlas migrations into a pre-deploy Job.
7. **Fix multi-replica state & lifecycle (`SCALE-05`, `ARCH-04`, `ARCH-05`):** Move `ArtifactPreviews` to PostgreSQL/Memorystore, set `persistence.enabled: false`, advertise worker headless DNS, fix `lostAndRestore` on dead worker routes, and fix `SIGTERM` drain ordering in worker/render/API.
8. **Close P0 abuse & disclosure vectors (`SAAS-01`, `SAAS-02`, `SEC-05`, `OPS-01`):** Enforce global per-user quotas (including workspace count cap + transactional instance creation), clamp `fs.max_files`, add `suspended_at` kill-switches for users/workspaces, fix per-IP rate limiting + `http.Server` timeouts + `CookieSecure`, sanitize `500` responses, and emit structured GCP JSON logs.

### Phase 2: P1 Commercial SaaS, Observability & Tenant Fairness
1. **Observability (`OPS-02`, `OPS-03`):** Export OpenTelemetry / Prometheus metrics and `traceparent` / `X-Cloud-Trace-Context` traces, add a DB-aware `/readyz` on API plus `PodDisruptionBudget` / HPA, and add `gen-check` + `web` + `e2e` + `atlas migrate lint` to CI with Artifact Registry publishing.
2. **Per-tenant fairness & egress caps (`SAAS-01`):** Add per-workspace concurrency semaphores on exec/invoke/test/render and cumulative outbound HTTP request/byte budgets.
3. **Plans, metering & billing (`SAAS-03`):** Introduce workspace entitlement tiers, an append-only usage ledger, and Stripe / Cloud Billing integration.
4. **KMS & auth hardening (`SEC-05`, `SEC-06`, `SAAS-04`):** Wrap per-workspace DEKs with **GCP Cloud KMS** (versioned ciphertexts), require explicit `allowed_domains` on secrets, bind OIDC users by immutable `google_sub`, replace direct email `AddMember`/`PutShare` with blind invitations, remove `?token=` URL auth, and implement cascading account/workspace hard deletion.

### Phase 3: P2 Scale & Serverless Evolution
1. **Stateless serverless worker pool:** Separate stateless `Application.Invoke` execution from stateful `Instance` REPL processes so bursty invocations can autoscale on stateless compute (Cloud Run or GKE HPA) without pre-allocated child processes.
2. **Pluggable durable VFS (`EP-0006`):** Back `/work` snapshots with Google Cloud Storage for hibernatable long-lived notebooks and worker maintenance live-drain.
3. **Enterprise compliance:** Streaming audit log sinks (Cloud Logging / BigQuery / Pub/Sub), custom domains, and VPC-SC / dedicated single-tenant worker pool tiers.
