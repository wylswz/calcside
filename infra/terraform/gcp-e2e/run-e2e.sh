#!/usr/bin/env bash
# Provision ephemeral GCP E2E acceptance resources with Terraform, run live
# conformance tests against GCS, Cloud KMS, and Secret Manager, and always
# destroy the provisioned resources on exit.
set -euo pipefail

SCRIPT_DIR="$(cd "$(dirname "${BASH_SOURCE[0]}")" && pwd)"
REPO_ROOT="$(cd "${SCRIPT_DIR}/../../.." && pwd)"

PROJECT_ID="${GCP_PROJECT:-${TF_VAR_project_id:-}}"
REGION="${GCP_REGION:-${TF_VAR_region:-us-central1}}"
ENABLE_KMS="${GCP_ENABLE_KMS:-${TF_VAR_enable_kms:-true}}"
EXISTING_RING="${GCP_EXISTING_KMS_KEY_RING_ID:-${TF_VAR_existing_kms_key_ring_id:-}}"
EXISTING_KEY="${GCP_EXISTING_KMS_CRYPTO_KEY_ID:-${TF_VAR_existing_kms_crypto_key_id:-}}"
KEEP_RESOURCES="false"

for arg in "$@"; do
  case "$arg" in
    --keep) KEEP_RESOURCES="true" ;;
    -h|--help)
      cat <<'EOF'
Usage: GCP_PROJECT=<project-id> infra/terraform/gcp-e2e/run-e2e.sh [--keep]

Environment variables:
  GCP_PROJECT                       Required GCP project ID
  GCP_REGION                        GCP region (default: us-central1)
  GCP_ENABLE_KMS                    Enable Cloud KMS test key (default: true)
  GCP_EXISTING_KMS_KEY_RING_ID      Optional existing KMS key ring ID to reuse
  GCP_EXISTING_KMS_CRYPTO_KEY_ID    Optional existing KMS crypto key ID to reuse
  CALCSIDE_TEST_GCP_USE_GCLOUD_TOKEN Set to 1 to fall back to gcloud auth print-access-token when local ADC is unset

Flags:
  --keep                            Skip terraform destroy on exit (prints state path for manual teardown)
EOF
      exit 0
      ;;
    *)
      echo "unknown argument: $arg" >&2
      exit 2
      ;;
  esac
done

if [[ -z "${PROJECT_ID}" ]]; then
  echo "error: set GCP_PROJECT (or TF_VAR_project_id)" >&2
  exit 2
fi

for tool in terraform go; do
  if ! command -v "$tool" >/dev/null 2>&1; then
    echo "error: required tool not found: $tool" >&2
    exit 2
  fi
done

if [[ "${CALCSIDE_TEST_GCP_USE_GCLOUD_TOKEN:-0}" == "1" && -z "${GOOGLE_OAUTH_ACCESS_TOKEN:-}" ]]; then
  if ! command -v gcloud >/dev/null 2>&1; then
    echo "error: CALCSIDE_TEST_GCP_USE_GCLOUD_TOKEN=1 requires gcloud" >&2
    exit 2
  fi
  GOOGLE_OAUTH_ACCESS_TOKEN="$(gcloud auth print-access-token --quiet)"
  export GOOGLE_OAUTH_ACCESS_TOKEN
fi

STATE_DIR="$(mktemp -d "${TMPDIR:-/tmp}/calcside-gcp-e2e.XXXXXX")"
STATE_FILE="${STATE_DIR}/terraform.tfstate"

TF_VARS=(
  "-var=project_id=${PROJECT_ID}"
  "-var=region=${REGION}"
  "-var=enable_kms=${ENABLE_KMS}"
)
if [[ -n "${EXISTING_RING}" ]]; then
  TF_VARS+=("-var=existing_kms_key_ring_id=${EXISTING_RING}")
fi
if [[ -n "${EXISTING_KEY}" ]]; then
  TF_VARS+=("-var=existing_kms_crypto_key_id=${EXISTING_KEY}")
fi

cleanup() {
  local exit_code=$?
  if [[ "${KEEP_RESOURCES}" == "true" ]]; then
    echo "==> --keep set; state retained at ${STATE_FILE}"
    echo "==> Destroy manually with: terraform -chdir=${SCRIPT_DIR} destroy ${TF_VARS[*]}"
    exit "${exit_code}"
  fi
  if [[ -f "${STATE_FILE}" ]]; then
    echo "==> Destroying ephemeral GCP E2E resources..."
    terraform -chdir="${SCRIPT_DIR}" destroy -auto-approve -input=false "${TF_VARS[@]}" || true
  fi
  rm -rf "${STATE_DIR}"
  exit "${exit_code}"
}
trap cleanup EXIT

echo "==> Initializing Terraform in ${SCRIPT_DIR}"
terraform -chdir="${SCRIPT_DIR}" init -reconfigure -input=false -upgrade=false -backend-config="path=${STATE_FILE}"

echo "==> Provisioning ephemeral GCP E2E resources in project ${PROJECT_ID} (${REGION})"
terraform -chdir="${SCRIPT_DIR}" apply -auto-approve -input=false "${TF_VARS[@]}"

BUCKET="$(terraform -chdir="${SCRIPT_DIR}" output -raw bucket_name)"
KMS_KEY="$(terraform -chdir="${SCRIPT_DIR}" output -raw kms_key_name)"
SECRET_PREFIX="$(terraform -chdir="${SCRIPT_DIR}" output -raw secret_prefix)"
WS_ID="$(terraform -chdir="${SCRIPT_DIR}" output -raw test_workspace_id)"
SEC_ID="$(terraform -chdir="${SCRIPT_DIR}" output -raw test_secret_id)"
OP_VAL="$(terraform -chdir="${SCRIPT_DIR}" output -raw expected_operator_secret_value)"
TENANT_VAL="$(terraform -chdir="${SCRIPT_DIR}" output -raw expected_tenant_secret_value)"

echo "==> Running live GCP conformance tests (bucket=${BUCKET}, prefix=${SECRET_PREFIX})"
CALCSIDE_TEST_GCP_PROJECT="${PROJECT_ID}" \
CALCSIDE_TEST_GCP_BUCKET="${BUCKET}" \
CALCSIDE_TEST_GCP_KMS_KEY="${KMS_KEY}" \
CALCSIDE_TEST_GCP_SECRET_PREFIX="${SECRET_PREFIX}" \
CALCSIDE_TEST_GCP_WORKSPACE_ID="${WS_ID}" \
CALCSIDE_TEST_GCP_SECRET_ID="${SEC_ID}" \
CALCSIDE_TEST_GCP_OP_SECRET_VALUE="${OP_VAL}" \
CALCSIDE_TEST_GCP_TENANT_SECRET_VALUE="${TENANT_VAL}" \
  go -C "${REPO_ROOT}/server" test -race -v ./internal/cloud/gcp -run TestLiveGCPProviders
