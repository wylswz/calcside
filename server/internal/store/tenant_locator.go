package store

import "context"

// TenantResourceKind identifies the tenant-owned entity kind resolved by the
// narrow legacy tenant locator.
type TenantResourceKind string

const (
	ResourceInstance    TenantResourceKind = "instance"
	ResourceExecution   TenantResourceKind = "execution"
	ResourcePolicy      TenantResourceKind = "policy"
	ResourceLLMProvider TenantResourceKind = "llm_provider"
	ResourceSecret      TenantResourceKind = "secret"
	ResourceAPIKey      TenantResourceKind = "api_key"
	ResourceApplication TenantResourceKind = "application"
	ResourceRun         TenantResourceKind = "run"
	ResourceInterrupt   TenantResourceKind = "interrupt"
	ResourceModule      TenantResourceKind = "module"
)

// TenantLocation holds ONLY the owning workspace ID and resource kind for an
// opaque legacy resource identifier. It MUST NOT carry specs, files,
// ciphertexts, secrets, code, or object bytes.
type TenantLocation struct {
	WorkspaceID string
	Kind        TenantResourceKind
}

// TenantLocator is the narrow lookup interface restricted to the access /
// tenant-resolution layer for legacy unqualified resource routes. After
// resolving the owning workspace and authorizing the actor, all subsequent
// row reads, mutations, and deletes MUST use workspace-scoped store methods.
type TenantLocator interface {
	LocateTenantResource(ctx context.Context, kind TenantResourceKind, id string) (TenantLocation, error)
}
