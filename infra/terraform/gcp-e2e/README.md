# GCP E2E Acceptance Infrastructure (Terraform)

Repeatable, ephemeral Terraform configuration for end-to-end acceptance testing of Calcside's managed GCP cloud providers (`server/internal/cloud/gcp`) and GKE Workload Identity Helm integration:

- **Cloud Storage (`cloud.ObjectStore`)** — regional bucket with uniform bucket-level access, enforced public access prevention, disabled soft-delete, 1-day safety lifecycle rule, and `force_destroy = true`.
- **Cloud KMS (`cloud.KeyProvider`)** — symmetric `ENCRYPT_DECRYPT` key (24h minimum destroy schedule) with optional reuse of an existing key ring or key via `existing_kms_key_ring_id` / `existing_kms_crypto_key_id`.
- **Secret Manager (`cloud.SecretSource`)** — disjoint operator (`<prefix>-op-worker_shared_key`) and tenant (`<prefix>-t-<workspace-namespace>-<secret_id>`) secrets with random per-run payloads and an automatic 1-hour expiry TTL safety net.
- **Optional Workload Identity GSA** — when `create_workload_identity_sa = true`, creates a least-privilege Google Service Account scoped strictly to the provisioned bucket, KMS key, and two secrets (plus optional `roles/iam.workloadIdentityUser` binding to a GKE Kubernetes `ServiceAccount`).

## Quick Start: One-Command Provider Conformance E2E

```bash
# Uses local ADC (~/.config/gcloud/application_default_credentials.json) by default.
# Pass CALCSIDE_TEST_GCP_USE_GCLOUD_TOKEN=1 if ADC is not configured locally.
GCP_PROJECT=<your-project-id> make gcp-e2e
```

Reuse a single Cloud KMS key ring across repeated runs so GCP does not accumulate empty undeletable key ring shells:

```bash
GCP_PROJECT=<your-project-id> \
GCP_EXISTING_KMS_KEY_RING_ID=projects/<your-project-id>/locations/us-central1/keyRings/<ring> \
  make gcp-e2e
```

The runner script (`run-e2e.sh`) stores state in a temporary directory and registers an `EXIT` trap that always runs `terraform destroy -auto-approve`, even if tests fail.

## Manual Provisioning for GKE Helm E2E Acceptance

```bash
cd infra/terraform/gcp-e2e
cp terraform.tfvars.example terraform.tfvars
# Edit terraform.tfvars (set project_id, create_workload_identity_sa = true, gke_ksa_name = "calcside")

terraform init
terraform apply

# Inspect ready-to-use Helm values for charts/calcside:
terraform output -json helm_cloud_values

# Always tear down after acceptance:
terraform destroy
```

## Notes on Cleanup

- **GCS & Secret Manager**: `terraform destroy` deletes the bucket (including all test objects) and all provisioned secrets immediately with zero residual resources.
- **Cloud KMS**: GCP does not allow deleting `KeyRing` or `CryptoKey` shells; `terraform destroy` schedules newly created key versions for destruction (`24h` minimum window) and removes them from state. Use `existing_kms_key_ring_id` or `existing_kms_crypto_key_id` on repeat runs, or set `enable_kms = false` for GCS + Secret Manager–only runs.
- **Project APIs**: `enable_apis = true` sets `disable_on_destroy = false` so destroying ephemeral test infra never disrupts other workloads in the project.
