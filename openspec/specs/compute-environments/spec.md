# Compute, Environments, and Workspace Quotas

## Purpose

Decouple application code from runtime configuration and compute capacity by modeling **Environments** (`dev`, `debug`, `deploy`), standardized **Engine Profiles** (`xs`..`xl`), **Workspace Quotas**, and **Application Deployments** (`Application Release × Environment × Engine Size`).

## Requirements

### Requirement: Standardized Engine Profiles
The platform SHALL provide a read-only catalog of standardized compute engine profiles (`xs`, `s`, `m`, `l`, `xl`), each defining memory limit, max execution steps, timeout, max output bytes, and `quota_units`.

#### Scenario: List engine profiles
- **GIVEN** an authenticated workspace member
- **WHEN** the client requests `GET /api/v1/engine-profiles`
- **THEN** the response returns the ordered `xs` through `xl` profiles with their resource limits and `quota_units`

### Requirement: Workspace Environments
Each workspace SHALL manage named environments classified as `dev` (notebooks), `debug` (application debugging), or `deploy` (published applications). An environment SHALL hold environment variables, extension connection bindings, policies, allowed engine sizes, and a default engine size.

#### Scenario: Default environments are seeded per workspace
- **GIVEN** a newly created workspace with no environments
- **WHEN** a member lists `GET /api/v1/workspaces/:id/environments`
- **THEN** the workspace receives default `dev`, `debug`, and `prod` environments

#### Scenario: Delete environment with active deployment is rejected
- **GIVEN** an environment with an active application deployment
- **WHEN** an editor attempts to delete the environment
- **THEN** the server rejects the deletion with conflict until deployments are removed

### Requirement: Workspace Quotas and Deployment Admission
Each workspace SHALL have compute ceilings (`max_engine_units`, `max_deployments`, `max_instances`) editable by workspace owners. Deploying an application to an environment SHALL enforce both the environment's `allowed_engine_sizes` and the workspace's remaining engine-unit and deployment quotas.

#### Scenario: Deploy rejected when engine size is disallowed by environment
- **GIVEN** a `staging` environment allowing only `["s", "m"]`
- **WHEN** an editor deploys an application to `staging` with engine size `xl`
- **THEN** the deployment is rejected with invalid input

#### Scenario: Deploy rejected when workspace engine quota is exceeded
- **GIVEN** a workspace with `max_engine_units = 6` and an active `m` (4-unit) deployment
- **WHEN** an editor attempts to deploy another `m` (4-unit) deployment
- **THEN** the deployment is rejected with quota exceeded and no quota is leaked
