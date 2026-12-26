import { useState } from 'react'
import { useMutation, useQuery, useQueryClient } from '@tanstack/react-query'
import { api } from '../api'
import { Button, Confirm, Field, Modal, Notice, SwapLabel, Tag } from './ui'
import { Select } from '../ui/core'
import { fmtTime } from '../format'
import type { EngineProfile, WorkspaceEnvironment } from '../pages/Environments'
import type { QuotaStatus } from '../pages/ComputeQuota'

interface ApplicationDeployment {
  id: string
  workspace_id: string
  application_id: string
  environment_id: string
  environment_name: string
  environment_kind: 'dev' | 'debug' | 'deploy'
  release_id: string
  engine_size: string
  engine_units: number
  engine_profile?: EngineProfile
  status: string
  updated_at: string
}

export function AppDeploymentsModal({
  appId,
  appName,
  workspaceId,
  onClose,
}: {
  appId: string
  appName: string
  workspaceId: string
  onClose: () => void
}) {
  const qc = useQueryClient()
  const [envId, setEnvId] = useState('')
  const [engineSize, setEngineSize] = useState('')
  const [err, setErr] = useState('')
  const [removing, setRemoving] = useState<ApplicationDeployment | null>(null)

  const depsQ = useQuery({
    queryKey: ['app-deployments', appId],
    queryFn: () => api.get<{ deployments: ApplicationDeployment[] }>(`/api/v1/applications/${appId}/deployments`),
  })

  const envsQ = useQuery({
    queryKey: ['environments', workspaceId],
    queryFn: () => api.get<{ environments: WorkspaceEnvironment[] }>(`/api/v1/workspaces/${workspaceId}/environments`),
  })

  const profQ = useQuery({
    queryKey: ['engine-profiles'],
    queryFn: () => api.get<{ profiles: EngineProfile[] }>('/api/v1/engine-profiles'),
  })

  const quotaQ = useQuery({
    queryKey: ['workspace-quota', workspaceId],
    queryFn: () => api.get<QuotaStatus>(`/api/v1/workspaces/${workspaceId}/quota`),
  })

  const envs = envsQ.data?.environments ?? []
  const profiles = profQ.data?.profiles ?? []
  const deps = depsQ.data?.deployments ?? []
  const quota = quotaQ.data

  const selectedEnv = envs.find((e) => e.id === envId) ?? envs.find((e) => e.kind === 'deploy') ?? envs[0]
  const allowedSizes = selectedEnv?.allowed_engine_sizes ?? []
  const effectiveSize = allowedSizes.includes(engineSize) ? engineSize : (selectedEnv?.default_engine_size ?? allowedSizes[0] ?? 's')
  const selectedProfile = profiles.find((p) => p.id === effectiveSize)

  const existingForEnv = deps.find((d) => d.environment_id === selectedEnv?.id)
  const projectedUnits = quota
    ? quota.used_engine_units - (existingForEnv?.engine_units ?? 0) + (selectedProfile?.quota_units ?? 0)
    : 0
  const overQuota = quota ? projectedUnits > quota.max_engine_units : false

  const deploy = useMutation({
    mutationFn: () =>
      api.post<ApplicationDeployment>(`/api/v1/applications/${appId}/deployments`, {
        environment_id: selectedEnv?.id,
        engine_size: effectiveSize,
      }),
    onSuccess: () => {
      qc.invalidateQueries({ queryKey: ['app-deployments', appId] })
      qc.invalidateQueries({ queryKey: ['workspace-quota'] })
      setErr('')
    },
    onError: (e: Error) => setErr(e.message),
  })

  return (
    <Modal
      title={`Deployments · ${appName}`}
      onClose={onClose}
      wide
      footer={<Button size="sm" onClick={onClose}>Done</Button>}
    >
      <div className="space-y-4">
        <p className="text-xs text-sec">
          Deploy this application to an Environment with a standardized Compute Engine size. Runtime variables, connection bindings, and compute quotas are enforced per environment.
        </p>

        {err && <Notice tone="warning">{err}</Notice>}

        <div className="p-3.5 rounded-lg border border-line bg-paper/50 space-y-3">
          <div className="flex items-center justify-between gap-2">
            <span className="text-xs font-medium text-ink">Deploy or resize environment target</span>
            {quota && (
              <span className={'text-xs font-mono tabular-nums ' + (overQuota ? 'text-danger font-medium' : 'text-mute')}>
                Quota preview: {projectedUnits} / {quota.max_engine_units} units
              </span>
            )}
          </div>

          <div className="grid grid-cols-1 md:grid-cols-2 gap-3">
            <Field label="Target environment">
              <Select
                value={selectedEnv?.id ?? ''}
                onChange={(v) => {
                  setEnvId(v)
                  const next = envs.find((e) => e.id === v)
                  if (next) setEngineSize(next.default_engine_size)
                }}
                options={envs.map((e) => ({
                  value: e.id,
                  label: `${e.name} (${e.kind})`,
                }))}
              />
            </Field>
            <Field label="Compute engine size">
              <Select
                value={effectiveSize}
                onChange={setEngineSize}
                options={profiles
                  .filter((p) => allowedSizes.includes(p.id))
                  .map((p) => ({
                    value: p.id,
                    label: `${p.label} · ${p.memory_mb} MiB · ${p.quota_units}u`,
                  }))}
              />
            </Field>
          </div>

          <div className="flex items-center justify-between gap-2">
            <span className="text-xs text-mute">
              {selectedProfile
                ? `${selectedProfile.memory_mb} MiB RAM · ${(selectedProfile.max_steps / 1_000_000).toFixed(1)}M steps · ${Math.round(selectedProfile.exec_timeout_ms / 1000)}s timeout`
                : 'Select an environment and engine size'}
            </span>
            <Button
              variant="primary"
              size="sm"
              disabled={!selectedEnv || !effectiveSize || overQuota || deploy.isPending}
              onClick={() => { setErr(''); deploy.mutate() }}
            >
              <SwapLabel
                show={deploy.isPending ? 'Deploying…' : existingForEnv ? 'Update deployment' : 'Deploy'}
                options={['Deploy', 'Update deployment', 'Deploying…']}
              />
            </Button>
          </div>
        </div>

        <div className="space-y-2">
          <div className="text-xs font-medium text-sec">Active deployments ({deps.length})</div>
          {deps.length === 0 ? (
            <div className="p-4 rounded-lg border border-dashed border-line text-center text-xs text-mute">
              Not deployed to any environment yet. Select an environment and engine size above to deploy.
            </div>
          ) : (
            <div className="border border-line rounded-lg overflow-hidden bg-surface divide-y divide-line">
              {deps.map((d) => (
                <div key={d.id} className="px-3.5 py-2.5 flex items-center justify-between gap-3">
                  <div className="min-w-0 space-y-0.5">
                    <div className="flex items-center gap-2">
                      <span className="font-mono text-sm font-medium text-ink">{d.environment_name || d.environment_id}</span>
                      <Tag>{d.environment_kind}</Tag>
                      <Tag>{d.engine_size.toUpperCase()} · {d.engine_units}u</Tag>
                    </div>
                    <div className="text-xs text-mute font-mono tabular-nums">
                      release {d.release_id || 'draft'} · updated {fmtTime(d.updated_at)}
                    </div>
                  </div>
                  <Button size="xs" variant="danger" onClick={() => setRemoving(d)}>Remove</Button>
                </div>
              ))}
            </div>
          )}
        </div>
      </div>

      {removing && (
        <Confirm
          title={`Remove deployment from "${removing.environment_name}"`}
          confirm="Remove"
          pending="Removing…"
          tone="danger"
          action={async () => {
            await api.del(`/api/v1/applications/${appId}/deployments/${removing.id}`)
            qc.invalidateQueries({ queryKey: ['app-deployments', appId] })
            qc.invalidateQueries({ queryKey: ['workspace-quota'] })
            setRemoving(null)
          }}
          onClose={() => setRemoving(null)}
        >
          Remove this application from <code className="font-mono">{removing.environment_name}</code> and release {removing.engine_units} engine quota units?
        </Confirm>
      )}
    </Modal>
  )
}
