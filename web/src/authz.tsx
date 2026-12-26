import type { ReactNode } from 'react'
import { useQuery } from '@tanstack/react-query'
import { api } from './api'

export type ResourceType =
  | 'workspace'
  | 'instance'
  | 'application'
  | 'environment'
  | 'connection'
  | 'secret'
  | 'llm_provider'
  | 'policy'
  | 'module'

export type Permission =
  | 'view'
  | 'run'
  | 'edit'
  | 'use'
  | 'invoke'
  | 'publish'
  | 'configure'
  | 'deploy'
  | 'manage'
  | 'delete'
  | 'write_files'
  | 'share'
  | 'manage_triggers'
  | 'manage_settings'
  | 'manage_members'
  | 'manage_grants'
  | 'view_audit'
  | 'create_instance'
  | 'create_application'
  | 'manage_environments'
  | 'view_compute'
  | 'manage_compute_quota'
  | 'view_secrets'
  | 'manage_secrets'
  | 'manage_extensions'
  | 'manage_connections'
  | 'view_llm_providers'
  | 'manage_llm_providers'
  | 'view_policies'
  | 'manage_policies'
  | 'view_modules'
  | 'manage_modules'
  | 'manage_api_keys'
  | 'resolve_interrupt'

export interface CapabilityCheckItem {
  resource_type: ResourceType
  resource_id: string
  permission: Permission
}

export interface CapabilityCheckResult extends CapabilityCheckItem {
  allowed: boolean
}

interface BatchCheckResponse {
  engine: string
  results: CapabilityCheckResult[]
}

/**
 * Evaluates a batch of fine-grained Subject × Permission × Resource
 * checks against the backend Policy Enforcement Point (/api/v1/authz/check).
 * Always fails closed (false) while unresolved or on error.
 */
export function useCapabilities(checks: CapabilityCheckItem[]) {
  const valid = checks.filter((c) => c.resource_id.trim() !== '')
  const key = valid.map((c) => `${c.resource_type}:${c.resource_id}#${c.permission}`).join(',')

  const q = useQuery({
    queryKey: ['authz-check', key],
    enabled: valid.length > 0,
    staleTime: 15_000,
    queryFn: () => api.post<BatchCheckResponse>('/api/v1/authz/check', { checks: valid }),
  })

  const map = new Map<string, boolean>()
  for (const r of q.data?.results ?? []) {
    map.set(`${r.resource_type}:${r.resource_id}#${r.permission}`, r.allowed)
  }

  return {
    engine: q.data?.engine,
    isLoading: q.isLoading,
    can: (resourceType: ResourceType, resourceId: string, permission: Permission) =>
      map.get(`${resourceType}:${resourceId}#${permission}`) === true,
  }
}

/**
 * Single capability guard hook backed by /api/v1/authz/check.
 * Fails closed (false) while loading or on backend failure.
 */
export function useCan(resourceType: ResourceType, resourceId: string, permission: Permission) {
  const { can, isLoading, engine } = useCapabilities(
    resourceId ? [{ resource_type: resourceType, resource_id: resourceId, permission }] : [],
  )
  return {
    allowed: resourceId ? can(resourceType, resourceId, permission) : false,
    isLoading,
    engine,
  }
}

/**
 * Declarative capability guard component: renders children only when the
 * authoritative backend authorization engine (Local ReBAC or SpiceDB)
 * grants the requested permission.
 */
export function Can({
  resourceType,
  resourceId,
  permission,
  fallback = null,
  children,
}: {
  resourceType: ResourceType
  resourceId: string
  permission: Permission
  fallback?: ReactNode
  children: ReactNode
}) {
  const { allowed } = useCan(resourceType, resourceId, permission)
  return <>{allowed ? children : fallback}</>
}
