import { useState } from 'react'
import { useMutation, useQuery, useQueryClient } from '@tanstack/react-query'
import { api, currentWorkspace } from '../api'
import { useCan } from '../authz'
import { Button, Field, Notice, PageHeader, SwapLabel, inputCls } from '../components/ui'
import type { EngineProfile } from './Environments'

export interface QuotaStatus {
  workspace_id: string
  max_engine_units: number
  used_engine_units: number
  max_deployments: number
  active_deployments: number
  max_instances: number
  active_instances: number
  updated_at: string
}

function QuotaMeter({ label, used, max, unit }: { label: string; used: number; max: number; unit: string }) {
  const pct = max > 0 ? Math.min(100, Math.round((used / max) * 100)) : 0
  const barTone = pct >= 90 ? 'bg-danger' : pct >= 70 ? 'bg-warn' : 'bg-accent'
  return (
    <div className="p-4 rounded-lg border border-line bg-surface space-y-2.5">
      <div className="flex items-baseline justify-between gap-2">
        <span className="text-xs font-medium text-sec">{label}</span>
        <span className="text-xs font-mono text-mute tabular-nums">{pct}%</span>
      </div>
      <div className="flex items-baseline gap-1.5 font-mono tabular-nums">
        <span className="text-2xl font-semibold text-ink">{used}</span>
        <span className="text-sm text-mute">/ {max} {unit}</span>
      </div>
      <div className="h-1.5 w-full rounded-full bg-paper overflow-hidden border border-line/60">
        <div className={'h-full rounded-full ' + barTone} style={{ width: `${pct}%` }} />
      </div>
    </div>
  )
}

function fmtSteps(n: number): string {
  if (n >= 1_000_000) return `${(n / 1_000_000).toFixed(n % 1_000_000 === 0 ? 0 : 1)}M`
  if (n >= 1_000) return `${(n / 1_000).toFixed(0)}K`
  return String(n)
}

function fmtBytes(n: number): string {
  if (n >= 1024 * 1024) return `${(n / (1024 * 1024)).toFixed(0)} MiB`
  return `${Math.round(n / 1024)} KiB`
}

export default function ComputeQuota({ bare = false, workspaceId }: { bare?: boolean; workspaceId?: string }) {
  const qc = useQueryClient()
  const wsId = workspaceId || currentWorkspace() || ''
  const { allowed: isOwner } = useCan('workspace', wsId, 'manage_compute_quota')

  const quotaQ = useQuery({
    queryKey: ['workspace-quota', wsId],
    enabled: !!wsId,
    queryFn: () => api.get<QuotaStatus>(`/api/v1/workspaces/${wsId}/quota`),
  })

  const profQ = useQuery({
    queryKey: ['engine-profiles'],
    queryFn: () => api.get<{ profiles: EngineProfile[] }>('/api/v1/engine-profiles'),
  })

  const quota = quotaQ.data
  const profiles = profQ.data?.profiles ?? []

  const [editing, setEditing] = useState(false)
  const [maxUnits, setMaxUnits] = useState('')
  const [maxDeps, setMaxDeps] = useState('')
  const [maxInsts, setMaxInsts] = useState('')
  const [err, setErr] = useState('')

  const startEdit = () => {
    if (!quota) return
    setMaxUnits(String(quota.max_engine_units))
    setMaxDeps(String(quota.max_deployments))
    setMaxInsts(String(quota.max_instances))
    setErr('')
    setEditing(true)
  }

  const save = useMutation({
    mutationFn: () =>
      api.put<QuotaStatus>(`/api/v1/workspaces/${wsId}/quota`, {
        max_engine_units: Number(maxUnits),
        max_deployments: Number(maxDeps),
        max_instances: Number(maxInsts),
      }),
    onSuccess: () => {
      qc.invalidateQueries({ queryKey: ['workspace-quota'] })
      setEditing(false)
    },
    onError: (e: Error) => setErr(e.message),
  })

  return (
    <div className={bare ? 'space-y-6' : 'max-w-5xl mx-auto space-y-6'}>
      <PageHeader
        title="Compute & quota"
        actions={
          isOwner && quota && !editing ? (
            <Button size="sm" onClick={startEdit}>Adjust quota</Button>
          ) : undefined
        }
      >
        Workspace-level compute ceilings and standardized engine profiles shared across deployments and debug runs.
      </PageHeader>

      {err && <Notice tone="warning">{err}</Notice>}
      {quotaQ.error && <Notice tone="warning">{(quotaQ.error as Error).message}</Notice>}

      {quota && (
        <div className="grid grid-cols-1 md:grid-cols-3 gap-3">
          <QuotaMeter label="Engine units allocated" used={quota.used_engine_units} max={quota.max_engine_units} unit="units" />
          <QuotaMeter label="Active deployments" used={quota.active_deployments} max={quota.max_deployments} unit="deploys" />
          <QuotaMeter label="Running instances" used={quota.active_instances} max={quota.max_instances} unit="instances" />
        </div>
      )}

      {editing && quota && (
        <div className="p-4 rounded-lg border border-line bg-surface space-y-3">
          <div className="text-sm font-medium text-ink">Update workspace compute ceilings</div>
          <div className="grid grid-cols-1 md:grid-cols-3 gap-3">
            <Field label="Max engine units">
              <input className={inputCls + ' font-mono tabular-nums'} type="number" min={1} max={10000} value={maxUnits} onChange={(e) => setMaxUnits(e.target.value)} />
              <div className="text-[11px] text-mute mt-1">Sum of quota units across active deployments</div>
            </Field>
            <Field label="Max deployments">
              <input className={inputCls + ' font-mono tabular-nums'} type="number" min={1} max={1000} value={maxDeps} onChange={(e) => setMaxDeps(e.target.value)} />
              <div className="text-[11px] text-mute mt-1">Total active environment deployments</div>
            </Field>
            <Field label="Max instances">
              <input className={inputCls + ' font-mono tabular-nums'} type="number" min={1} max={1000} value={maxInsts} onChange={(e) => setMaxInsts(e.target.value)} />
              <div className="text-[11px] text-mute mt-1">Concurrent running notebook / debug instances</div>
            </Field>
          </div>
          <div className="flex items-center justify-end gap-2">
            <Button size="sm" onClick={() => setEditing(false)}>Cancel</Button>
            <Button variant="primary" size="sm" disabled={save.isPending} onClick={() => { setErr(''); save.mutate() }}>
              <SwapLabel show={save.isPending ? 'Saving…' : 'Save quota'} options={['Save quota', 'Saving…']} />
            </Button>
          </div>
        </div>
      )}

      <div className="space-y-2.5">
        <div>
          <h3 className="text-sm font-medium text-ink">Standardized engine profiles</h3>
          <p className="text-xs text-sec mt-0.5">Applications remain pure code; compute memory, step budgets, and timeouts are bound at deployment time via engine size.</p>
        </div>
        <div className="border border-line rounded-lg overflow-hidden bg-surface">
          <table className="w-full text-sm">
            <thead>
              <tr className="border-b border-line text-left text-xs text-mute bg-paper/60">
                <th className="py-2.5 px-4 font-medium">Profile</th>
                <th className="py-2.5 px-3 font-medium text-right">Memory</th>
                <th className="py-2.5 px-3 font-medium text-right">Max steps</th>
                <th className="py-2.5 px-3 font-medium text-right">Timeout</th>
                <th className="py-2.5 px-3 font-medium text-right">Max output</th>
                <th className="py-2.5 px-4 font-medium text-right">Quota cost</th>
              </tr>
            </thead>
            <tbody className="divide-y divide-line">
              {profiles.map((p) => (
                <tr key={p.id} className="hover:bg-paper/40">
                  <td className="py-3 px-4">
                    <div className="font-mono font-medium text-ink">{p.label}</div>
                    <div className="text-xs text-sec mt-0.5">{p.description}</div>
                  </td>
                  <td className="py-3 px-3 text-right font-mono text-xs tabular-nums text-body">{p.memory_mb} MiB</td>
                  <td className="py-3 px-3 text-right font-mono text-xs tabular-nums text-body">{fmtSteps(p.max_steps)}</td>
                  <td className="py-3 px-3 text-right font-mono text-xs tabular-nums text-body">{Math.round(p.exec_timeout_ms / 1000)}s</td>
                  <td className="py-3 px-3 text-right font-mono text-xs tabular-nums text-body">{fmtBytes(p.max_output_bytes)}</td>
                  <td className="py-3 px-4 text-right font-mono text-xs tabular-nums font-medium text-ink">{p.quota_units} {p.quota_units === 1 ? 'unit' : 'units'}</td>
                </tr>
              ))}
            </tbody>
          </table>
        </div>
      </div>
    </div>
  )
}
