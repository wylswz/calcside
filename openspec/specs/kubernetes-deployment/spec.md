# Kubernetes Deployment Specification

## Purpose

Defines the supported Kubernetes production topology for enterprise self-deployed Calcside, including traffic separation, worker identity and egress controls, stateless rollouts, and release-time database migration behavior across local and managed-cloud Kubernetes.

## Requirements

### Requirement: Kubernetes is the only supported cloud compute topology

Production deployment artifacts SHALL target Kubernetes for the API, renderer and workers. Cloud Run services, Cloud Run worker pools and Cloud Run-specific configuration SHALL NOT be represented as supported deployment modes.

#### Scenario: The chart renders Kubernetes workloads

- **GIVEN** the production Helm values
- **WHEN** the chart is rendered
- **THEN** it contains an API Deployment, a renderer Deployment and a worker StatefulSet
- **AND** it contains no Cloud Run service or worker-pool configuration

#### Scenario: Cloud Run documentation is absent from the enterprise deployment path

- **GIVEN** the enterprise deployment documentation
- **WHEN** the supported architecture is described
- **THEN** Kubernetes is the only compute architecture presented for enterprise deployment

### Requirement: Public and internal control-plane traffic are separated

The system SHALL serve worker registration, worker synchronization, extension-tree callbacks and other `/internal/v1` operations on a cluster-internal listener that is never mounted on the client-facing ingress. Client-facing ingress SHALL expose only console, API, auth, MCP and preview routes intended for enterprise users.

#### Scenario: Internal routes are not publicly routed

- **GIVEN** a rendered production ingress or gateway manifest
- **WHEN** its routes are inspected
- **THEN** no `/internal/v1` path is exposed to the client-facing listener

#### Scenario: Workers use the internal service address

- **GIVEN** a worker started in Kubernetes
- **WHEN** it registers with the API
- **THEN** the callback targets the cluster-internal API service and internal listener port

### Requirement: Worker identity uses managed identity without static cloud credentials

Kubernetes workloads SHALL authenticate to cloud resources through the platform's managed identity mechanism, such as GCP Workload Identity, rather than stored cloud access keys. Cloud service accounts SHALL follow least privilege and worker identities SHALL have no broad project or secret access by default.

#### Scenario: No cloud access key is mounted

- **GIVEN** a production deployment using GCP resources
- **WHEN** the API, worker and renderer pod specifications are inspected
- **THEN** no cloud provider access-key secret or service-account key file is mounted

#### Scenario: A workload selects its dedicated identity

- **GIVEN** distinct cloud permissions for API and worker workloads
- **WHEN** their service accounts are rendered
- **THEN** each workload is bound only to its dedicated managed identity

### Requirement: Worker egress is network-restricted by default

Production worker pods SHALL have egress policy that denies cloud metadata endpoints, cluster control-plane endpoints and private network ranges except operator-approved enterprise destinations. The policy SHALL permit DNS and required API, object-storage, database and approved egress only.

#### Scenario: Metadata egress is denied

- **GIVEN** the production worker network policy
- **WHEN** a worker pod attempts to reach the cloud metadata address
- **THEN** the network policy denies the connection

#### Scenario: Required cluster traffic still works

- **GIVEN** the production worker network policy
- **WHEN** the worker performs DNS resolution and calls the internal API service
- **THEN** both connections are permitted

### Requirement: Database migrations run once per release

Production deployments SHALL run schema migrations as a single release-scoped Kubernetes Job or equivalent one-shot step before application rollout. API replica startup MUST NOT run migrations from every pod's init container.

#### Scenario: Scale-out does not migrate

- **GIVEN** a release whose migration job already succeeded
- **WHEN** the API deployment scales from two pods to five
- **THEN** none of the new API pods runs a migration init container

#### Scenario: Rollout waits for migration success

- **GIVEN** a release requiring a schema migration
- **WHEN** the migration job fails
- **THEN** the new application version is not rolled into service

### Requirement: API replicas are stateless and rolling-deployable

The production API tier SHALL run at least two replicas without depending on a read-write-once volume or pod-local runtime state. Runtime state needed across requests SHALL be stored in the database, object storage or another shared service.

#### Scenario: Two API replicas deploy without a shared RWO volume

- **GIVEN** production values with `replicaCount` greater than one
- **WHEN** the chart is rendered
- **THEN** the API uses a rolling deployment and no read-write-once runtime PVC

#### Scenario: A preview survives pod routing

- **GIVEN** a preview object written through one API replica
- **WHEN** the browser request reaches another API replica
- **THEN** the preview is served successfully from shared storage

### Requirement: Local and managed-cloud Kubernetes share one contract

The same deployment contract SHALL support local Kubernetes, GCP Kubernetes and future Azure AKS or AWS EKS clusters by configuration, with local Kubernetes treated as a first-class enterprise target rather than a development-only mode. Cloud-specific behavior SHALL be selected through explicit provider configuration rather than separate product architectures.

#### Scenario: Local Kubernetes uses local providers

- **GIVEN** a local Kubernetes values file
- **WHEN** the chart is rendered
- **THEN** object storage and key management select local providers without cloud identity annotations

#### Scenario: GKE selects GCP providers

- **GIVEN** GKE production values
- **WHEN** the chart is rendered
- **THEN** GCP providers and Workload Identity bindings are selected
