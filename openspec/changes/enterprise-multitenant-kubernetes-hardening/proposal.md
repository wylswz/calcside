# Proposal

## Why

Calcside must become an enterprise self-deployable multi-tenant service that runs in customer-controlled Kubernetes environments while preserving strict isolation between workspaces, users and execution workloads. The current architecture still has launch-blocking gaps in tenant isolation, internal control-plane exposure, memory enforcement, persistent-application placement, database behavior, abuse containment, and multi-replica state.

## What Changes

- **BREAKING** Remove Cloud Run as a supported deployment target and standardize enterprise deployment on Kubernetes with separate client-facing and internal control-plane listeners.
- Add cloud resource interfaces for runtime object storage, preview blobs, encryption/key management, and secret-source integration; provide first-class local Kubernetes/development implementations plus managed-cloud implementations that use platform identity rather than static cloud credentials.
- Close tenant-isolation gaps: mandatory metadata/SSRF defenses with operator-controlled private-network policy, bounded ports and headers, strict child-process environment allowlists, wired memory/CPU/pids limits, workspace/user suspension, global quota enforcement, per-tenant fairness, and safer authentication/rate-limit behavior.
- Rework persistent-application placement from one replica per application on every worker to bounded per-application replica placement with horizontally useful capacity.
- Fix multi-replica and database reliability: bounded SQL pools and simple-protocol support, bounded queries/aggregates, batch writes, indexes and retention, shared artifact preview storage, rolling-update-safe Helm state, worker route invalidation, and ordered SIGTERM draining.
- Add enterprise-operational controls: structured logs, sanitized client-facing errors, metrics/tracing hooks, DB-aware readiness, migration Job separation, and CI checks for generated code, specs, web, e2e, migrations, and release artifacts.
- Design formal verification before implementation for high-risk state machines: bounded persistent placement, worker/control-plane lifecycle, quota admission, suspension, invitations, and route recovery.
- Make tenant scope mandatory below the service layer: object storage, key management, tenant secret resolution and tenant-owned persistence access require an authorized workspace scope rather than bare resource IDs.
- Scope runtime object storage to product objects such as artifact previews, export intermediates, and future runtime artifacts. Container images, Helm charts, and CI release artifacts remain registry/chart concerns rather than runtime object storage.

## Capabilities

### New Capabilities

- `kubernetes-deployment`: Kubernetes-only deployment topology, client/internal listener separation, Helm networking and lifecycle behavior, workload identity, migration rollout, and production probes.
- `cloud-resources`: backend-neutral runtime object storage, key-management/envelope-encryption, and secret-source interfaces with local and managed-cloud implementations.
- `tenant-guardrails`: multi-tenant quotas, suspension, abuse prevention, per-tenant fairness, authentication rate limits, and noisy-neighbor controls.
- `datastore-lifecycle`: SQL connection pool bounds, bounded hot-path queries, batching, indexes, retention/pruning, and migration-safety behavior for PostgreSQL and SQLite.
- `service-observability`: structured logs, sanitized error disclosure, metrics/tracing, request correlation, audit-loss visibility, and production readiness signals.

### Modified Capabilities

- `execution`: mandatory network isolation defaults, memory/resource limits, secret scoping, VFS file-count enforcement, and safe execution/listing behavior.
- `execution-routing`: internal control-plane isolation, worker address validation, route invalidation, child environment isolation, cgroup fallback behavior, and shutdown draining.
- `persistent-instances`: bounded per-application replica placement, lease renewal batching, capacity accounting, and worker-drain behavior.
- `instance-files`: shared artifact preview storage across API replicas and stricter VFS object-count quotas.
- `applications`: safer interrupt resume token transport and bounded invoke/test concurrency behavior.
- `api-keys`: bounded key counts and rate/fairness interaction for high-volume authentication and execution paths.
- `llm-providers`: provider secret injection scoped to explicitly selected providers instead of every workspace provider.
- `workspaces`: workspace-count/user quota interaction, suspension semantics, and non-enumerating member/share workflows.

## Impact

Affected areas include the Go API/worker/store/scheduler/runtime packages, vault and encryption code, artifact preview storage, the OpenAPI contract, Helm chart and Kubernetes manifests, migration layout, CI/release workflows, console behavior for suspension/quota errors, and deployment documentation. Local Kubernetes is a first-class target. GCP/GKE is the initial managed-cloud reference implementation; Azure AKS and AWS EKS consume the same abstractions when their providers land.

Out of scope: a serverless rewrite of stateful notebook execution, durable migration of Starlark globals, public self-serve SaaS signup/billing/marketplace systems, full AWS or Azure provider implementations in this change, customer-facing audit export, and the separate pluggable durable `/work` VFS backend tracked by `pluggable-instance-vfs`.
