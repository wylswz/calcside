output "project_id" {
  description = "Target GCP project ID."
  value       = var.project_id
}

output "region" {
  description = "GCP region where E2E resources live."
  value       = var.region
}

output "bucket_name" {
  description = "Ephemeral GCS bucket backing cloud.ObjectStore."
  value       = google_storage_bucket.runtime_objects.name
}

output "kms_key_ring_id" {
  description = "Cloud KMS key ring ID (reusable across future E2E runs via existing_kms_key_ring_id)."
  value       = local.kms_key_ring_id
}

output "kms_key_name" {
  description = "Cloud KMS crypto key resource name backing cloud.KeyProvider (empty if enable_kms = false)."
  value       = local.kms_key_name
}

output "secret_prefix" {
  description = "Secret Manager logical prefix backing cloud.SecretSource."
  value       = local.secret_prefix
}

output "operator_secret_id" {
  description = "Provisioned operator Secret Manager secret ID."
  value       = google_secret_manager_secret.operator_worker_key.secret_id
}

output "tenant_secret_id" {
  description = "Provisioned tenant-scoped Secret Manager secret ID."
  value       = google_secret_manager_secret.tenant_sample.secret_id
}

output "test_workspace_id" {
  description = "Workspace ID bound to the provisioned tenant secret."
  value       = var.test_workspace_id
}

output "test_secret_id" {
  description = "Logical tenant secret ID bound to the provisioned tenant secret."
  value       = var.test_secret_id
}

output "expected_operator_secret_value" {
  description = "Generated operator secret value for live E2E assertion."
  value       = local.operator_secret_value
  sensitive   = true
}

output "expected_tenant_secret_value" {
  description = "Generated tenant secret value for live E2E assertion."
  value       = local.tenant_secret_value
  sensitive   = true
}

output "api_service_account_email" {
  description = "Least-privilege GSA email for GKE Workload Identity (empty if create_workload_identity_sa = false)."
  value       = var.create_workload_identity_sa ? google_service_account.api[0].email : ""
}

output "helm_cloud_values" {
  description = "Helm values block wiring charts/calcside to the provisioned GCP E2E resources."
  value = {
    serviceAccount = var.create_workload_identity_sa ? {
      annotations = {
        "iam.gke.io/gcp-service-account" = google_service_account.api[0].email
      }
    } : {}
    cloud = {
      objectStore = {
        provider  = "gcp"
        gcpBucket = google_storage_bucket.runtime_objects.name
      }
      keyProvider = {
        provider  = var.enable_kms ? "gcp" : "local"
        gcpKMSKey = local.kms_key_name
      }
      secretSource = {
        provider        = "gcp"
        gcpProject      = var.project_id
        gcpSecretPrefix = local.secret_prefix
      }
    }
  }
}
