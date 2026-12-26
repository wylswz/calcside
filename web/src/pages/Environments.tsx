import { useState } from 'react'
import { useMutation, useQuery, useQueryClient } from '@tanstack/react-query'
import { Layers } from 'lucide-react'
import { api, currentWorkspace } from '../api'
import { useCan } from '../authz'
import { Button, Confirm, Field, Modal, ModalCancel, Notice, PageHeader, SwapLabel, inputCls } from '../components/ui'
import { ResourceShareModal } from '../components/ResourceShareModal'
import { EmptyState, Select } from '../ui/core'
import { fmtTime } from '../format'

export interface WorkspaceEnvironment {
  id: string
  workspace_id: string
  name: string
  kind: 'dev' | 'debug' | 'deploy'
  description: string
  env_vars: Record<string, string>
  connection_bindings: Record<string, string>
  policies: string[]
  allowed_engine_sizes: string[]
  default_engine_size: string
  created_at: string
  updated_at: string
}

export interface EngineProfile {
  id: string
  label: string
  description: string
  memory_mb: number
  max_steps: number
  exec_timeout_ms: number
  max_output_bytes: number
  quota_units: number
}

const NAME_RE = /^[a-z0-9][a-z0-9_-]{0,47}$/

function kindBadgeCls(kind: WorkspaceEnvironment['kind']): string {
  if (kind === 'deploy') return 'border-live/40 bg-live/10 text-ink'
  if (kind === 'debug') return 'border-accent/40 bg-accent/10 text-ink'
  return 'border-line bg-paper text-sec'
}

function kindLabel(kind: WorkspaceEnvironment['kind']): string {
  if (kind === 'deploy') return 'Deploy'
  if (kind === 'debug') return 'Debug'
  return 'Dev'
}

function kvToText(m: Record<string, string>): string {
  return Object.entries(m ?? {}).map(([k, v]) => `${k}=${v}`).join('\n')
}

function textToKV(raw: string): Record<string, string> {
  const out: Record<string, string> = {}
  for (const line of raw.split('\n')) {
    const trimmed = line.trim()
    if (!trimmed || trimmed.startsWith('#')) continue
    const idx = trimmed.indexOf('=')
    if (idx <= 0) continue
    const k = trimmed.slice(0, idx).trim()
    const v = trimmed.slice(idx + 1).trim()
    if (k) out[k] = v
  }
  return out
}

function EnvironmentModal({
  env,
  profiles,
  workspaceId,
  onClose,
}: {
  env: WorkspaceEnvironment | null
  profiles: EngineProfile[]
  workspaceId: string
  onClose: () => void
}) {
  const qc = useQueryClient()
  const [name, setName] = useState(env?.name ?? '')
  const [kind, setKind] = useState<WorkspaceEnvironment['kind']>(env?.kind ?? 'deploy')
  const [description, setDescription] = useState(env?.description ?? '')
  const [allowedSizes, setAllowedSizes] = useState<string[]>(env?.allowed_engine_sizes ?? ['s', 'm'])
  const [defaultSize, setDefaultSize] = useState(env?.default_engine_size ?? 's')
  const [envVarsText, setEnvVarsText] = useState(kvToText(env?.env_vars ?? {}))
  const [bindingsText, setBindingsText] = useState(kvToText(env?.connection_bindings ?? {}))
  const [err, setErr] = useState('')

  const toggleSize = (id: string) => {
    setAllowedSizes((prev) => {
      const next = prev.includes(id) ? prev.filter((x) => x !== id) : [...prev, id]
      if (next.length > 0 && !next.includes(defaultSize)) {
        setDefaultSize(next[0])
      }
      return next
    })
  }

  const save = useMutation({
    mutationFn: () => {
      const body = {
        name: name.trim().toLowerCase(),
        kind,
        description: description.trim(),
        env_vars: textToKV(envVarsText),
        connection_bindings: textToKV(bindingsText),
        allowed_engine_sizes: allowedSizes,
        default_engine_size: defaultSize,
      }
      return env
        ? api.patch<WorkspaceEnvironment>(`/api/v1/environments/${env.id}`, body)
        : api.post<WorkspaceEnvironment>(`/api/v1/workspaces/${workspaceId}/environments`, body)
    },
    onSuccess: () => {
      qc.invalidateQueries({ queryKey: ['environments'] })
      onClose()
    },
    onError: (e: Error) => setErr(e.message),
  })

  const valid = NAME_RE.test(name.trim().toLowerCase()) && allowedSizes.length > 0 && allowedSizes.includes(defaultSize)

  return (
    <Modal
      title={env ? `Edit environment · ${env.name}` : 'New environment'}
      onClose={onClose}
      wide
      footer={
        <>
          <ModalCancel />
          <Button
            variant="primary"
            disabled={!valid || save.isPending}
            onClick={() => { setErr(''); save.mutate() }}
          >
            <SwapLabel show={save.isPending ? 'Saving…' : env ? 'Save changes' : 'Create environment'} options={['Create environment', 'Save changes', 'Saving…']} />
          </Button>
        </>
      }
    >
      {err && <Notice tone="warning">{err}</Notice>}
      <div className="grid grid-cols-1 md:grid-cols-2 gap-3">
        <Field label="Name">
          <input
            className={inputCls + ' font-mono'}
            value={name}
            onChange={(e) => setName(e.target.value)}
            placeholder="staging"
          />
          <div className="text-[11px] text-mute mt-1">Lowercase slug, e.g. staging, prod-eu, debug</div>
        </Field>
        <Field label="Environment kind">
          <Select
            value={kind}
            onChange={(v) => setKind(v as WorkspaceEnvironment['kind'])}
            options={[
              { value: 'deploy', label: 'Deploy — published releases' },
              { value: 'debug', label: 'Debug — isolated app debugging' },
              { value: 'dev', label: 'Dev — interactive notebooks' },
            ]}
          />
          <div className="text-[11px] text-mute mt-1">Dev for notebooks, Debug for app testing, Deploy for releases</div>
        </Field>
      </div>
      <Field label="Description">
        <input
          className={inputCls}
          value={description}
          onChange={(e) => setDescription(e.target.value)}
          placeholder="Pre-production staging environment"
        />
      </Field>
      <Field label="Allowed compute engine sizes">
        <div className="flex flex-wrap gap-2">
          {profiles.map((p) => {
            const active = allowedSizes.includes(p.id)
            return (
              <button
                key={p.id}
                type="button"
                onClick={() => toggleSize(p.id)}
                className={
                  'px-3 py-1.5 rounded-md border text-xs font-mono cursor-pointer ' +
                  (active
                    ? 'border-accent bg-accent/10 text-ink font-medium'
                    : 'border-line bg-surface text-sec hover:border-line-strong')
                }
              >
                {p.id.toUpperCase()} · {p.memory_mb} MiB · {p.quota_units}u
              </button>
            )
          })}
        </div>
        <div className="text-[11px] text-mute mt-1">Select which standardized engine profiles can run in this environment.</div>
      </Field>
      <Field label="Default engine size">
        <Select
          value={defaultSize}
          onChange={setDefaultSize}
          options={profiles
            .filter((p) => allowedSizes.includes(p.id))
            .map((p) => ({ value: p.id, label: `${p.label} (${p.memory_mb} MiB · ${p.quota_units} quota units)` }))}
        />
      </Field>
      <div className="grid grid-cols-1 md:grid-cols-2 gap-3">
        <Field label="Environment variables">
          <textarea
            className={inputCls + ' font-mono text-xs min-h-[84px]'}
            value={envVarsText}
            onChange={(e) => setEnvVarsText(e.target.value)}
            placeholder={'LOG_LEVEL=info\nREGION=us-east-1'}
          />
          <div className="text-[11px] text-mute mt-1">KEY=VALUE per line (non-secret runtime config)</div>
        </Field>
        <Field label="Connection bindings">
          <textarea
            className={inputCls + ' font-mono text-xs min-h-[84px]'}
            value={bindingsText}
            onChange={(e) => setBindingsText(e.target.value)}
            placeholder={'github=github-prod\nllm=deepseek-prod'}
          />
          <div className="text-[11px] text-mute mt-1">alias=connection_name per line</div>
        </Field>
      </div>
    </Modal>
  )
}

export default function Environments({ bare = false, workspaceId }: { bare?: boolean; workspaceId?: string }) {
  const qc = useQueryClient()
  const wsId = workspaceId || currentWorkspace() || ''
  const { allowed: canEdit } = useCan('workspace', wsId, 'manage_environments')
  const [editing, setEditing] = useState<WorkspaceEnvironment | 'new' | null>(null)
  const [sharing, setSharing] = useState<WorkspaceEnvironment | null>(null)
  const [deleting, setDeleting] = useState<WorkspaceEnvironment | null>(null)
  const [delErr, setDelErr] = useState('')

  const envQ = useQuery({
    queryKey: ['environments', wsId],
    enabled: !!wsId,
    queryFn: () => api.get<{ environments: WorkspaceEnvironment[] }>(`/api/v1/workspaces/${wsId}/environments`),
  })

  const profQ = useQuery({
    queryKey: ['engine-profiles'],
    queryFn: () => api.get<{ profiles: EngineProfile[] }>('/api/v1/engine-profiles'),
  })

  const envs = envQ.data?.environments ?? []
  const profiles = profQ.data?.profiles ?? []

  return (
    <div className={bare ? 'space-y-4' : 'max-w-5xl mx-auto space-y-5'}>
      <PageHeader
        title="Environments"
        actions={
          canEdit ? (
            <Button variant="primary" size="sm" onClick={() => setEditing('new')}>
              New environment
            </Button>
          ) : undefined
        }
      >
        Isolate runtime configuration, extension connection bindings, and permitted compute engine sizes across Dev, Debug, and Deploy targets.
      </PageHeader>

      {delErr && <Notice tone="warning">{delErr}</Notice>}
      {envQ.error && <Notice tone="warning">{(envQ.error as Error).message}</Notice>}

      {envs.length === 0 && !envQ.isLoading ? (
        <EmptyState
          icon={<Layers className="w-5 h-5" />}
          title="No environments yet"
          description="Create an environment to separate development, debugging, and production compute settings."
          action={canEdit ? <Button variant="primary" size="sm" onClick={() => setEditing('new')}>New environment</Button> : undefined}
        />
      ) : (
        <div className="border border-line rounded-lg overflow-hidden bg-surface">
          <table className="w-full text-sm">
            <thead>
              <tr className="border-b border-line text-left text-xs text-mute bg-paper/60">
                <th className="py-2.5 px-4 font-medium">Environment</th>
                <th className="py-2.5 px-3 font-medium">Kind</th>
                <th className="py-2.5 px-3 font-medium">Allowed engines</th>
                <th className="py-2.5 px-3 font-medium">Config</th>
                <th className="py-2.5 px-3 font-medium">Updated</th>
                {canEdit && <th className="py-2.5 px-4 font-medium text-right">Actions</th>}
              </tr>
            </thead>
            <tbody className="divide-y divide-line">
              {envs.map((env) => {
                const varCount = Object.keys(env.env_vars ?? {}).length
                const bindCount = Object.keys(env.connection_bindings ?? {}).length
                return (
                  <tr key={env.id} className="hover:bg-paper/40">
                    <td className="py-3 px-4 align-top">
                      <div className="font-mono font-medium text-ink">{env.name}</div>
                      {env.description && <div className="text-xs text-sec mt-0.5">{env.description}</div>}
                    </td>
                    <td className="py-3 px-3 align-top">
                      <span className={'inline-flex items-center px-2 py-0.5 rounded text-xs font-medium border ' + kindBadgeCls(env.kind)}>
                        {kindLabel(env.kind)}
                      </span>
                    </td>
                    <td className="py-3 px-3 align-top">
                      <div className="flex flex-wrap gap-1">
                        {(env.allowed_engine_sizes ?? []).map((sz) => (
                          <span
                            key={sz}
                            className={
                              'px-1.5 py-0.5 rounded text-[11px] font-mono tabular-nums border ' +
                              (sz === env.default_engine_size
                                ? 'border-accent/50 bg-accent/10 text-ink font-medium'
                                : 'border-line bg-paper text-sec')
                            }
                            title={sz === env.default_engine_size ? 'Default size' : undefined}
                          >
                            {sz.toUpperCase()}{sz === env.default_engine_size ? ' · default' : ''}
                          </span>
                        ))}
                      </div>
                    </td>
                    <td className="py-3 px-3 align-top text-xs text-sec tabular-nums">
                      <div>{varCount} env {varCount === 1 ? 'var' : 'vars'}</div>
                      <div className="text-mute">{bindCount} {bindCount === 1 ? 'binding' : 'bindings'}</div>
                    </td>
                    <td className="py-3 px-3 align-top text-xs text-mute tabular-nums">
                      {fmtTime(env.updated_at)}
                    </td>
                    {canEdit && (
                      <td className="py-3 px-4 align-top text-right whitespace-nowrap">
                        <div className="inline-flex items-center gap-1.5">
                          <Button size="xs" onClick={() => setSharing(env)}>Share</Button>
                          <Button size="xs" onClick={() => setEditing(env)}>Edit</Button>
                          <Button size="xs" variant="danger" onClick={() => { setDelErr(''); setDeleting(env) }}>Delete</Button>
                        </div>
                      </td>
                    )}
                  </tr>
                )
              })}
            </tbody>
          </table>
        </div>
      )}

      {editing && (
        <EnvironmentModal
          env={editing === 'new' ? null : editing}
          profiles={profiles}
          workspaceId={wsId}
          onClose={() => setEditing(null)}
        />
      )}

      {sharing && (
        <ResourceShareModal
          resourceType="environment"
          resourceId={sharing.id}
          resourceName={sharing.name}
          workspaceId={wsId}
          onClose={() => setSharing(null)}
        />
      )}

      {deleting && (
        <Confirm
          title={`Delete environment "${deleting.name}"`}
          confirm="Delete"
          pending="Deleting…"
          tone="danger"
          action={async () => {
            try {
              await api.del(`/api/v1/environments/${deleting.id}`)
              qc.invalidateQueries({ queryKey: ['environments'] })
              setDeleting(null)
            } catch (e) {
              setDelErr((e as Error).message)
              setDeleting(null)
            }
          }}
          onClose={() => setDeleting(null)}
        >
          Remove environment <code className="font-mono">{deleting.name}</code>? Environments with active deployments cannot be deleted until deployments are removed.
        </Confirm>
      )}
    </div>
  )
}
