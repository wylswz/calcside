# Enterprise Kubernetes Readiness and Hardening Reference

This document has been superseded by the Kubernetes-only enterprise deployment and provider guides:

- **[Enterprise Kubernetes Deployment and Hardening Guide](enterprise-kubernetes-deployment.md)** — the authoritative topology, Helm configuration, traffic separation (`:8080` client vs. `:8081` internal), Workload Identity service accounts, worker egress NetworkPolicy, release-scoped migrations, and GKE Standard / local Kubernetes reference architectures.
- **[Cloud Resource Providers](cloud-providers.md)** — backend-neutral `ObjectStore`, `KeyProvider`, and `SecretSource` configuration for local Kubernetes and GCP (Cloud Storage, Cloud KMS, Secret Manager via Workload Identity, with static keys forbidden).

Kubernetes (`Deployment` for API and renderer, `StatefulSet` for workers) is the only supported production compute topology for enterprise multi-tenant Calcside deployments.
