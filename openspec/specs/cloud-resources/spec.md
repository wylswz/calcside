# Cloud Resources Specification

## Purpose

Defines backend-neutral runtime object storage, encryption-key management and secret-source access so Calcside can run the same product behavior on local Kubernetes, GCP, and future managed-cloud Kubernetes platforms without exposing cloud credentials to tenants.

## Requirements

### Requirement: Runtime object storage is backend-neutral

Runtime objects such as artifact previews, export intermediates and future runtime artifacts SHALL be stored through a product object-storage interface rather than pod-local memory or provider-specific code. Implementations SHALL exist for local development/Kubernetes and GCP object storage.

#### Scenario: A preview object is readable from any API replica

- **GIVEN** object storage configured for shared runtime objects
- **WHEN** one API replica writes a preview and another replica reads it
- **THEN** both replicas observe the same object until its expiry

#### Scenario: Provider errors are not leaked

- **GIVEN** an object-storage backend failure
- **WHEN** a caller receives the error
- **THEN** the response contains a stable product error without bucket names, credentials or provider response bodies

### Requirement: Runtime objects are bounded, scoped and expiring

Object access SHALL require an explicit server-authorized workspace scope. Providers SHALL generate object keys inside a tenant namespace rather than accepting caller-controlled raw keys. Writes and reads SHALL enforce product byte, count and expiry limits, and expired objects SHALL be deleted or become unavailable without manual cleanup.

#### Scenario: An expired preview is unavailable

- **GIVEN** a preview object older than its configured TTL
- **WHEN** its URL is opened
- **THEN** the object is not served and the storage backend no longer treats it as live data

#### Scenario: A cross-workspace key cannot be guessed

- **GIVEN** two workspaces writing runtime objects
- **WHEN** their object keys are compared
- **THEN** neither key reveals a sequential or workspace-guessable object name

### Requirement: Cloud-resource interfaces reject wrong-tenant references

Object storage, tenant secret resolution and tenant-owned encryption operations SHALL require an explicit workspace scope and SHALL validate that tenant-bound references or ciphertext identity match that scope before accessing the backend. A mismatched scope MUST NOT read, write, delete or decrypt another workspace's data.

#### Scenario: Wrong workspace cannot read an object reference

- **GIVEN** an object reference created in workspace A
- **WHEN** the object store is called with workspace B scope and that reference
- **THEN** the provider rejects the access before reading the object and returns a non-enumerating product error

#### Scenario: Wrong workspace cannot open tenant ciphertext

- **GIVEN** tenant ciphertext bound to workspace A and a stable secret identity
- **WHEN** decryption is attempted with workspace B scope or a different secret identity
- **THEN** decryption fails and no plaintext is returned

### Requirement: Cloud object storage uses managed identity

Cloud object-storage implementations SHALL authenticate with the hosting platform's managed identity and MUST NOT require long-lived cloud access keys in application secrets or environment variables. Local implementations SHALL use local filesystem or equivalent local services without cloud identity configuration.

#### Scenario: GCP uses Workload Identity

- **GIVEN** the GCP object-storage provider on GKE
- **WHEN** the runtime writes an object
- **THEN** authentication uses the pod's Workload Identity and no static GCP key is present

#### Scenario: A static cloud key is rejected

- **GIVEN** provider configuration containing a long-lived cloud access key
- **WHEN** the service starts
- **THEN** startup fails with a configuration error directing the operator to managed identity

### Requirement: Encryption keys are managed behind a key-provider interface

Vault and payload encryption SHALL use a key-management abstraction with versioned ciphertext metadata. A local provider SHALL support development and local Kubernetes, while the GCP provider SHALL use Cloud KMS-backed key protection without exposing key material to the application.

#### Scenario: Ciphertexts identify their key version

- **GIVEN** a newly encrypted vault secret
- **WHEN** its stored ciphertext is inspected
- **THEN** it carries a key identifier or version sufficient for decryption after rotation

#### Scenario: Old ciphertext remains readable after rotation

- **GIVEN** secrets written before a key rotation
- **WHEN** a newer key version becomes active
- **THEN** existing secrets can still be decrypted and new writes use the active version

### Requirement: Operator secrets resolve through a secret-source interface

Deployment and control-plane secrets SHALL resolve through a secret-source abstraction rather than hardcoding one storage backend. Local Kubernetes SHALL support mounted Kubernetes Secrets, and GCP SHALL support Secret Manager or Kubernetes Secrets supplied through Workload Identity-compatible deployment configuration.

#### Scenario: A missing required secret fails startup

- **GIVEN** a configured secret source that lacks the required worker shared key
- **WHEN** the API or worker starts
- **THEN** startup fails before serving traffic and names the missing logical secret

#### Scenario: Tenants cannot read operator secret sources

- **GIVEN** a user-controlled instance
- **WHEN** it attempts to access deployment secret source paths or object keys
- **THEN** the product exposes no such capability and the attempt is denied

### Requirement: Provider selection is explicit and validated

Deployments SHALL explicitly select object-storage, key-management and secret-source providers. Startup SHALL validate required provider settings and fail closed on unknown providers, inconsistent cloud identity configuration or missing local paths.

#### Scenario: An unknown provider refuses startup

- **GIVEN** object storage configured with an unsupported provider name
- **WHEN** the API starts
- **THEN** startup fails before serving traffic with a configuration error

#### Scenario: Future cloud providers implement the same contract

- **GIVEN** an Azure or AWS Kubernetes deployment
- **WHEN** provider implementations for those clouds are configured
- **THEN** the product uses the same object, key and secret interfaces without tenant-facing API changes
