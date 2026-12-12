variable "project_id" {
  description = "GCP project ID where ephemeral Calcside E2E acceptance resources are provisioned."
  type        = string

  validation {
    condition     = length(trimspace(var.project_id)) > 0
    error_message = "project_id must be a non-empty GCP project ID."
  }
}

variable "region" {
  description = "GCP region for the Cloud Storage bucket and Cloud KMS key ring."
  type        = string
  default     = "us-central1"
}

variable "name_prefix" {
  description = "Short lowercase alphanumeric prefix for ephemeral E2E resources (e.g. calcside-e2e)."
  type        = string
  default     = "calcside-e2e"

  validation {
    condition     = can(regex("^[a-z][a-z0-9-]{2,24}$", var.name_prefix))
    error_message = "name_prefix must match ^[a-z][a-z0-9-]{2,24}$."
  }
}

variable "enable_apis" {
  description = "Ensure required GCP APIs (Storage, Secret Manager, Cloud KMS) are enabled via Service Usage API (requires serviceusage.googleapis.com). Never disables APIs on destroy."
  type        = bool
  default     = false
}

variable "enable_kms" {
  description = "Provision or reuse a Cloud KMS symmetric encryption key for KeyProvider E2E testing."
  type        = bool
  default     = true
}

variable "existing_kms_key_ring_id" {
  description = "Optional existing Cloud KMS key ring resource ID (projects/<p>/locations/<l>/keyRings/<r>) to reuse instead of creating a new permanent key ring shell."
  type        = string
  default     = ""
}

variable "existing_kms_crypto_key_id" {
  description = "Optional existing Cloud KMS crypto key resource ID (projects/<p>/locations/<l>/keyRings/<r>/cryptoKeys/<k>) to reuse for E2E encryption tests."
  type        = string
  default     = ""
}

variable "kms_destroy_scheduled_duration" {
  description = "Scheduled destruction window for newly created Cloud KMS keys (minimum 86400s / 24h in GCP)."
  type        = string
  default     = "86400s"
}

variable "bucket_force_destroy" {
  description = "Allow terraform destroy to delete all runtime test objects inside the ephemeral GCS bucket."
  type        = bool
  default     = true
}

variable "secret_ttl" {
  description = "Automatic expiration TTL on ephemeral Secret Manager secrets as a cleanup safety net (e.g. 3600s)."
  type        = string
  default     = "3600s"
}

variable "test_workspace_id" {
  description = "Workspace ID used to compute the tenant-namespaced Secret Manager secret ID for E2E testing."
  type        = string
  default     = "ws_live_a"
}

variable "test_secret_id" {
  description = "Tenant secret logical ID used in Secret Manager E2E testing."
  type        = string
  default     = "sec_live_1"
}

variable "create_workload_identity_sa" {
  description = "Create a least-privilege Google Service Account with resource-scoped IAM bindings for GKE Workload Identity E2E acceptance."
  type        = bool
  default     = false
}

variable "gke_namespace" {
  description = "Kubernetes namespace hosting the Calcside API ServiceAccount (used when create_workload_identity_sa = true and gke_ksa_name is set)."
  type        = string
  default     = "calcside"
}

variable "gke_ksa_name" {
  description = "Optional Kubernetes ServiceAccount name for Calcside API pods to bind via roles/iam.workloadIdentityUser."
  type        = string
  default     = ""
}

variable "labels" {
  description = "Extra resource labels attached to provisioned E2E resources."
  type        = map(string)
  default     = {}
}
