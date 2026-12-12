# Enterprise Kubernetes Deployment and Hardening Guide

Calcside's only supported production compute architecture is **Kubernetes**: a stateless API `Deployment`, a stateless Vega-Lite renderer `Deployment`, and a worker `StatefulSet` deployed via the Helm chart in [`charts/calcside`](../charts/calcside).

Local / on-premises Kubernetes and managed-cloud Kubernetes (with **GKE Standard** as the initial managed reference, and AWS EKS / Azure AKS supported through the same provider contract) share one chart, one security model, and one operational contract.

## 1. Supported Topology

```
                  ┌──────────────────────────────────────────────┐
  Clients/Browsers│  Ingress / Gateway / Cloud Armor (TLS + WAF) │
  ───────────────►│   • Console + REST API + MCP + Auth (:8080)  │
                  │   • Wildcard *.preview.<domain> (:8080)      │
                  │   • NEVER routes /internal/v1/* or :8081     │
                  └──────────────────────┬───────────────────────┘
                                         │ ClusterIP :8080
                              ┌──────────▼──────────┐
                              │  calcside API pods  │  (Deployment, >= 2 replicas,
                              │  :8080 client       │   RollingUpdate, no RWO PVC)
                              │  :8081 internal     │
                              └──┬───────▲───────┬──┘
           :8090 runtime calls   │       │       │ :8091 chart render
         (HMAC + nonce replay)   │       │       ▼
                                 │       │  ┌─────────────────────┐
                                 │       │  │ calcside-render     │ (Deployment,
                                 │       │  │ (no egress NetPol)  │  readOnlyRootFS)
                                 ▼       │  └─────────────────────┘
                     ┌───────────────────┴───┐
                     │ calcside-worker pods  │  (StatefulSet, dedicated SA,
                     │ :8090 worker runtime  │   egress NetPol blocks metadata
                     │ registers -> :8081    │   and RFC1918/cluster ranges)
                     └───────────────────────┘
```

### Mandatory Separation Boundaries

1. **Public vs. Internal Listeners**:
   - `:8080` serves client-facing console, REST API, auth, MCP, and isolated artifact preview routes. `/internal/*` is explicitly absent (`404`) on `:8080`.
   - `:8081` (`<release>-internal` ClusterIP Service) serves `/internal/v1/*` (worker registration, heartbeat sync, replica preparation, and extension-tree callbacks).
   - `NetworkPolicy` restricts ingress to `:8081` strictly to worker pods (`app.kubernetes.io/component: worker`).
   - During a zero-downtime upgrade from older single-port workers, operators may temporarily set `config.dualMountInternal=true` and disable it immediately after workers restart onto `:8081`.
2. **Replay Protection & Advertised-Address Boundaries**:
   - Every API↔worker and worker→API call is signed with HMAC-SHA256 over method, path, timestamp (`±60s` window), single-use random nonce (`X-Calcside-Nonce`), and body digest.
   - Configure `config.workerAllowCIDRs` (cluster Pod CIDR) and/or `config.workerAllowDNSSuffixes` (headless StatefulSet DNS suffix such as `.calcside-worker.<ns>.svc.cluster.local`) so workers cannot advertise arbitrary external or metadata addresses. Link-local/cloud-metadata addresses (`169.254.0.0/16`, `fe80::/10`, `metadata.google.internal`) are unconditionally rejected.
3. **Release-Scoped Migrations & Stateless API Rollouts**:
   - `persistence.enabled` defaults to `false` so API pods mount no `ReadWriteOnce` PVC and deploy with `RollingUpdate`.
   - Schema migrations run once per release via a `batch/v1` `Job` (`helm.sh/hook: pre-install,pre-upgrade`). Scaling the API Deployment from 2 to N replicas never runs a migration init container; if a migration Job fails, Helm halts the rollout before replacing serving API pods.
4. **Distinct Least-Privilege Service Accounts**:
   - API (`<release>`), worker (`<release>-worker`), and renderer (`<release>-render`) each run under separate Kubernetes `ServiceAccount` objects with `automountServiceAccountToken: false`.
   - Never mount static cloud access keys or service-account JSON key files. Startup fails closed if static keys are configured.

## 2. First-Class Local / On-Premises Kubernetes Deployment

Local and self-managed Kubernetes clusters (kind, k3s, bare-metal, OpenShift, Rancher) use the same Helm contract with `local` cloud providers and PostgreSQL:

```yaml
# values-local-k8s.yaml
replicaCount: 2
persistence:
  enabled: false

database:
  driver: postgres
  postgres:
    existingSecret: calcside-postgres-creds
    existingSecretKey: dsn

config:
  consoleOrigin: https://calcside.corp.internal
  cookieSecure: true
  artifactPreviewBaseURL: https://preview.calcside.corp.internal
  workerAllowCIDRs:
    - "10.244.0.0/16"
  workerAllowDNSSuffixes:
    - ".calcside-worker.calcside.svc.cluster.local"

cloud:
  objectStore:
    provider: local
    localDir: /var/lib/calcside/objects
  keyProvider:
    provider: local
  secretSource:
    provider: local
    localOperatorDir: /var/run/secrets/calcside/operator

worker:
  replicaCount: 2
  networkPolicy:
    enabled: true
```

Mount a shared RWX/NFS volume (or object gateway) if running multi-replica `local` object storage, or mount the Kubernetes operator secret at `/var/run/secrets/calcside/operator` containing `worker_shared_key` and `secret_key` (see [`docs/cloud-providers.md`](cloud-providers.md)).

## 3. Managed GCP Reference Architecture (GKE Standard)

The reference GCP deployment runs exclusively on **GKE Standard** with Dataplane V2 (NetworkPolicy enforcement), **Cloud SQL for PostgreSQL** (private IP), **Cloud Armor** on the external HTTPS Load Balancer, and **Workload Identity**:

| Component | GCP Service / Binding | IAM Least Privilege |
|---|---|---|
| Ingress & WAF | GKE Gateway / External HTTPS LB + Cloud Armor | Routes `:8080` only (console + `*.preview.<domain>`); rate-limits auth/exec endpoints |
| Database | Cloud SQL for PostgreSQL (Private IP) | Separate migration role (Job) vs. runtime least-privilege role (API) |
| API SA (`<release>`) | Workload Identity → `calcside-api@<project>.iam.gserviceaccount.com` | `roles/storage.objectUser` on runtime-objects bucket, `roles/cloudkms.cryptoKeyEncrypterDecrypter` on vault key, `roles/secretmanager.secretAccessor` on scoped secrets |
| Worker SA (`<release>-worker`) | Workload Identity → dedicated empty GSA or no cloud binding | **Zero** GCS, KMS, Cloud SQL, or broad Secret Manager permissions |
| Render SA (`<release>-render`) | No cloud binding | Zero network egress, read-only root filesystem |

Example GKE values:

```yaml
# values-gke-prod.yaml
replicaCount: 2
persistence:
  enabled: false

serviceAccount:
  annotations:
    iam.gke.io/gcp-service-account: calcside-api@my-gcp-project.iam.gserviceaccount.com

worker:
  replicaCount: 3
  serviceAccount:
    annotations:
      iam.gke.io/gcp-service-account: calcside-worker@my-gcp-project.iam.gserviceaccount.com
  networkPolicy:
    enabled: true
    allowPublicEgress: true
  resources:
    requests:
      cpu: "2"
      memory: 4Gi
    limits:
      cpu: "2"
      memory: 4Gi

database:
  driver: postgres
  pool:
    maxOpenConns: 25
    maxIdleConns: 10
    connMaxLifetime: 30m
    connMaxIdleTime: 5m
    simpleProtocol: true
  postgres:
    existingSecret: calcside-cloudsql-runtime
    existingSecretKey: dsn
    migrationExistingSecret: calcside-cloudsql-migrate
    migrationExistingSecretKey: dsn

config:
  consoleOrigin: https://calcside.example.com
  cookieSecure: true
  artifactPreviewBaseURL: https://preview.calcside.example.com
  workerAllowCIDRs:
    - "10.48.0.0/14" # GKE Pod CIDR
  workerAllowDNSSuffixes:
    - ".calcside-worker.calcside.svc.cluster.local"

cloud:
  objectStore:
    provider: gcp
    gcpBucket: my-gcp-project-calcside-objects
  keyProvider:
    provider: gcp
    gcpKMSKey: projects/my-gcp-project/locations/us-central1/keyRings/calcside/cryptoKeys/vault
  secretSource:
    provider: gcp
    gcpProject: my-gcp-project
    gcpSecretPrefix: calcside
```

### Worker Node Isolation on GKE Standard

- Use a dedicated tainted node pool for `calcside-worker` pods with Guaranteed QoS (`requests == limits`).
- Enable writable cgroups on the worker node pool (or GKE Sandbox where kernel isolation is preferred over per-child cgroup accounting) so each sandbox child process receives isolated memory/CPU/PID ceilings.
- Ensure Dataplane V2 / NetworkPolicy enforcement is enabled so the chart's worker egress policy blocks `169.254.169.254` (metadata server) and internal VPC/cluster CIDRs in addition to Calcside's mandatory application-level SSRF checks.

## 4. Verification Checklist

Before promoting a release:

1. `make helm-lint` passes with zero errors (validates RollingUpdate, no RWO PVC, release migration Job, internal `:8081` Service, distinct ServiceAccounts, and worker metadata-blocking NetworkPolicy).
2. Confirm `/internal/v1/nodes/register` returns `404` on the public Ingress/Service (`:8080`) and accepts signed worker registrations on `<release>-internal:8081`.
3. Confirm no pod mounts a static cloud credential file or sets `CALCSIDE_GCP_CREDENTIALS_*` / `service_account` keys.
4. Run the release verification gate (`benchmark/deploy-release.py` and `benchmark/run-release.py`) across both `kind` and `compose`.
