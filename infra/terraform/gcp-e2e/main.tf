resource "random_id" "run" {
  byte_length = 4
}

resource "random_password" "operator_secret_payload" {
  length  = 32
  special = false
}

resource "random_password" "tenant_secret_payload" {
  length  = 32
  special = false
}

locals {
  run_suffix    = random_id.run.hex
  secret_prefix = "${replace(var.name_prefix, "-", "")}${local.run_suffix}"

  # Matches server/internal/cloud/scope.go TenantScope.Namespace():
  # hex(sha256("calcside/tenant-ns/v1\x00" + workspaceID)[:16])
  tenant_namespace = substr(sha256("calcside/tenant-ns/v1\u0000${var.test_workspace_id}"), 0, 32)

  operator_secret_id = "${local.secret_prefix}-op-worker_shared_key"
  tenant_secret_id   = "${local.secret_prefix}-t-${local.tenant_namespace}-${replace(var.test_secret_id, ".", "_")}"

  operator_secret_value = "e2e-op-${random_password.operator_secret_payload.result}"
  tenant_secret_value   = "e2e-tenant-${random_password.tenant_secret_payload.result}"

  common_labels = merge(
    {
      managed_by = "terraform"
      purpose    = "calcside-e2e"
      run_id     = local.run_suffix
    },
    var.labels,
  )

  required_apis = toset(compact([
    "storage.googleapis.com",
    "secretmanager.googleapis.com",
    var.enable_kms ? "cloudkms.googleapis.com" : "",
    var.create_workload_identity_sa ? "iam.googleapis.com" : "",
  ]))

  create_kms_key_ring   = var.enable_kms && var.existing_kms_crypto_key_id == "" && var.existing_kms_key_ring_id == ""
  create_kms_crypto_key = var.enable_kms && var.existing_kms_crypto_key_id == ""

  kms_key_ring_id = (
    var.existing_kms_key_ring_id != ""
    ? var.existing_kms_key_ring_id
    : (local.create_kms_key_ring ? google_kms_key_ring.e2e[0].id : "")
  )

  kms_key_name = (
    !var.enable_kms
    ? ""
    : (var.existing_kms_crypto_key_id != "" ? var.existing_kms_crypto_key_id : google_kms_crypto_key.vault[0].id)
  )
}

resource "google_project_service" "required" {
  for_each = var.enable_apis ? local.required_apis : toset([])

  project                    = var.project_id
  service                    = each.value
  disable_on_destroy         = false
  disable_dependent_services = false
}

# --- 1. Cloud Storage (cloud.ObjectStore) ---

resource "google_storage_bucket" "runtime_objects" {
  name                        = "${var.name_prefix}-${local.run_suffix}-${substr(sha256(var.project_id), 0, 8)}"
  project                     = var.project_id
  location                    = var.region
  storage_class               = "STANDARD"
  uniform_bucket_level_access = true
  public_access_prevention    = "enforced"
  force_destroy               = var.bucket_force_destroy
  labels                      = local.common_labels

  # Disable soft delete so terraform destroy removes ephemeral test artifacts immediately.
  soft_delete_policy {
    retention_duration_seconds = 0
  }

  # Safety-net lifecycle rule in case an E2E run terminates abnormally.
  lifecycle_rule {
    condition {
      age = 1
    }
    action {
      type = "Delete"
    }
  }

  depends_on = [google_project_service.required]
}

# --- 2. Cloud KMS (cloud.KeyProvider) ---
# Note: GCP Cloud KMS key rings and crypto keys cannot be permanently deleted;
# terraform destroy schedules key versions for destruction. Pass
# existing_kms_key_ring_id or existing_kms_crypto_key_id on subsequent runs to
# reuse a single dedicated E2E ring/key cleanly.

resource "google_kms_key_ring" "e2e" {
  count = local.create_kms_key_ring ? 1 : 0

  name     = "${var.name_prefix}-ring-${local.run_suffix}"
  project  = var.project_id
  location = var.region

  depends_on = [google_project_service.required]
}

resource "google_kms_crypto_key" "vault" {
  count = local.create_kms_crypto_key ? 1 : 0

  name                       = "${var.name_prefix}-vault-${local.run_suffix}"
  key_ring                   = local.kms_key_ring_id
  purpose                    = "ENCRYPT_DECRYPT"
  destroy_scheduled_duration = var.kms_destroy_scheduled_duration
  labels                     = local.common_labels

  version_template {
    algorithm        = "GOOGLE_SYMMETRIC_ENCRYPTION"
    protection_level = "SOFTWARE"
  }
}

# --- 3. Secret Manager (cloud.SecretSource) ---
# Operator and tenant secrets use strictly disjoint naming prefixes matching
# server/internal/cloud/gcp/secret_source.go and carry a short automatic TTL.

resource "google_secret_manager_secret" "operator_worker_key" {
  project   = var.project_id
  secret_id = local.operator_secret_id
  ttl       = var.secret_ttl
  labels    = local.common_labels

  replication {
    auto {}
  }

  depends_on = [google_project_service.required]
}

resource "google_secret_manager_secret_version" "operator_worker_key" {
  secret      = google_secret_manager_secret.operator_worker_key.id
  secret_data = local.operator_secret_value
}

resource "google_secret_manager_secret" "tenant_sample" {
  project   = var.project_id
  secret_id = local.tenant_secret_id
  ttl       = var.secret_ttl
  labels    = local.common_labels

  replication {
    auto {}
  }

  depends_on = [google_project_service.required]
}

resource "google_secret_manager_secret_version" "tenant_sample" {
  secret      = google_secret_manager_secret.tenant_sample.id
  secret_data = local.tenant_secret_value
}

# --- 4. Optional least-privilege API Service Account for GKE Workload Identity ---

resource "google_service_account" "api" {
  count = var.create_workload_identity_sa ? 1 : 0

  project      = var.project_id
  account_id   = substr("${var.name_prefix}-${local.run_suffix}", 0, 28)
  display_name = "Calcside API E2E (${local.run_suffix})"
  description  = "Ephemeral least-privilege GSA for Calcside GKE Workload Identity E2E acceptance."

  depends_on = [google_project_service.required]
}

resource "google_storage_bucket_iam_member" "api_objects" {
  count = var.create_workload_identity_sa ? 1 : 0

  bucket = google_storage_bucket.runtime_objects.name
  role   = "roles/storage.objectUser"
  member = "serviceAccount:${google_service_account.api[0].email}"
}

resource "google_kms_crypto_key_iam_member" "api_kms" {
  count = var.create_workload_identity_sa && var.enable_kms ? 1 : 0

  crypto_key_id = local.kms_key_name
  role          = "roles/cloudkms.cryptoKeyEncrypterDecrypter"
  member        = "serviceAccount:${google_service_account.api[0].email}"
}

resource "google_secret_manager_secret_iam_member" "api_operator_secret" {
  count = var.create_workload_identity_sa ? 1 : 0

  project   = var.project_id
  secret_id = google_secret_manager_secret.operator_worker_key.secret_id
  role      = "roles/secretmanager.secretAccessor"
  member    = "serviceAccount:${google_service_account.api[0].email}"
}

resource "google_secret_manager_secret_iam_member" "api_tenant_secret" {
  count = var.create_workload_identity_sa ? 1 : 0

  project   = var.project_id
  secret_id = google_secret_manager_secret.tenant_sample.secret_id
  role      = "roles/secretmanager.secretAccessor"
  member    = "serviceAccount:${google_service_account.api[0].email}"
}

resource "google_service_account_iam_member" "api_workload_identity" {
  count = var.create_workload_identity_sa && var.gke_ksa_name != "" ? 1 : 0

  service_account_id = google_service_account.api[0].name
  role               = "roles/iam.workloadIdentityUser"
  member             = "serviceAccount:${var.project_id}.svc.id.goog[${var.gke_namespace}/${var.gke_ksa_name}]"
}
