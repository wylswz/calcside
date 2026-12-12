# Cloud Resource Providers

Calcside isolates deployment-level runtime object storage, envelope encryption keys, and operator/tenant secret resolution behind backend-neutral Go interfaces in `server/internal/cloud`:

- **`ObjectStore`** — bounded, short-lived, tenant-namespaced runtime objects (artifact preview HTML, export intermediates). Callers never choose raw object keys; providers generate random server-side IDs under `tenant/<workspace-namespace>/<kind>/<random>`.
- **`KeyProvider`** — versioned authenticated encryption for vault secrets and durable run/interrupt payloads, binding `TenantScope` and stable resource AAD into every ciphertext.
- **`SecretSource`** — resolves operator control-plane secrets (`ResolveOperator`) separately from workspace-scoped secrets (`ResolveTenant`) so tenant code can never name deployment credentials.

Local Kubernetes is a first-class target alongside managed cloud Kubernetes (starting with GKE). Future AWS EKS and Azure AKS implementations plug into the same interfaces without tenant-facing API changes.

## Provider Selection

| Resource | Flag / Env Var | Supported Values | Default |
|---|---|---|---|
| Runtime object store | `--object-store-provider` / `CALCSIDE_OBJECT_STORE_PROVIDER` | `local`, `gcp` | `local` |
| Encryption key provider | `--key-provider` / `CALCSIDE_KEY_PROVIDER` | `local`, `gcp` | `local` |
| Secret source | `--secret-source` / `CALCSIDE_SECRET_SOURCE` | `local`, `gcp` | `local` |

Startup fails closed before serving traffic on unknown provider names, missing required provider fields, overlapping local operator/tenant secret directories, missing required operator secrets, or static cloud access keys.

## Local Kubernetes and Development (`local`)

Local providers require no cloud credentials:

```bash
CALCSIDE_OBJECT_STORE_PROVIDER=local
CALCSIDE_OBJECT_STORE_LOCAL_DIR=/var/lib/calcside/objects
CALCSIDE_KEY_PROVIDER=local
CALCSIDE_SECRET_SOURCE=local
CALCSIDE_SECRET_SOURCE_LOCAL_DIR=/var/run/secrets/calcside/operator
```

- **Mounted Kubernetes Secrets**: place logical operator secrets (`worker_shared_key`, optional `secret_key`) as files inside `CALCSIDE_SECRET_SOURCE_LOCAL_DIR`. In local development, `CALCSIDE_*` environment variables remain supported when no secret directory is configured.
- **Tenant secret isolation**: if `CALCSIDE_SECRET_SOURCE_TENANT_DIR` is used, it must be disjoint from `CALCSIDE_SECRET_SOURCE_LOCAL_DIR` and never falls back to environment variables.
- **Helm (`charts/calcside/values.yaml`)**: `cloud.objectStore.provider`, `cloud.keyProvider.provider`, and `cloud.secretSource.provider` default to `local`.

## Managed GCP on GKE (`gcp`)

GCP providers authenticate exclusively through **Application Default Credentials (GKE Workload Identity / Workload Identity Federation)**:

```bash
CALCSIDE_OBJECT_STORE_PROVIDER=gcp
CALCSIDE_GCP_BUCKET=my-calcside-runtime-objects
CALCSIDE_KEY_PROVIDER=gcp
CALCSIDE_GCP_KMS_KEY=projects/my-project/locations/us-central1/keyRings/calcside/cryptoKeys/vault
CALCSIDE_SECRET_SOURCE=gcp
CALCSIDE_GCP_PROJECT=my-project
CALCSIDE_GCP_SECRET_PREFIX=calcside
```

- **Cloud Storage (`gcp` object store)**: stores runtime objects under `tenant/<workspace-namespace>/<kind>/<random>` with expiry metadata and enforces configured byte/count caps.
- **Cloud KMS (`gcp` key provider)**: uses envelope encryption (random per-write 256-bit DEK wrapped by Cloud KMS with tenant-bound AAD, zeroed after use). KMS key material never enters the application.
- **Secret Manager (`gcp` secret source)**: reads operator secrets from `<prefix>-op-<logical_name>` and tenant secrets from `<prefix>-t-<workspace-namespace>-<secret_id>`.
- **No static cloud access keys**: long-lived `service_account` JSON keys (`GOOGLE_APPLICATION_CREDENTIALS` pointing to a service account key, `CALCSIDE_GCP_CREDENTIALS_JSON`, `CALCSIDE_GCP_CREDENTIALS_FILE`, `CALCSIDE_CLOUD_STATIC_KEY`) are rejected at startup.
- **Repeatable GCP E2E acceptance**: [`infra/terraform/gcp-e2e`](../infra/terraform/gcp-e2e/README.md) provisions ephemeral GCS, Cloud KMS, Secret Manager, and optional Workload Identity GSA resources, runs `TestLiveGCPProviders`, and tears everything down automatically via `GCP_PROJECT=<project> make gcp-e2e`.
