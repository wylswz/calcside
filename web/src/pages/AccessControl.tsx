import { useState } from 'react'
import { useMutation, useQuery, useQueryClient } from '@tanstack/react-query'
import { ShieldCheck } from 'lucide-react'
import { api, currentWorkspace } from '../api'
import { Can, Permission, ResourceType, useCan } from '../authz'
import { Button, Confirm, Field, Modal, ModalCancel, Notice, PageHeader, SwapLabel, inputCls } from '../components/ui'
import { EmptyState, Select } from '../ui/core'
import { fmtTime } from '../format'

interface ResourceGrant {
  id: string
  workspace_id: string
  resource_type: ResourceType
  resource_id: string
  relation: string
  subject_id: string
  subject_email?: string
  subject_name?: string
  granted_by: string
  created_at: string
}

interface AuthzStatus {
  engine: string
  healthy: boolean
}

const RELATIONS_BY_RESOURCE: Record<string, { value: string; label: string }[]> = {
  application: [
    { value: 'app_invoker', label: 'app_invoker — view & invoke only' },
    { value: 'app_editor', label: 'app_editor — edit, deploy & manage triggers' },
    { value: 'app_viewer', label: 'app_viewer — read-only' },
  ],
  environment: [
    { value: 'env_deployer', label: 'env_deployer — view & deploy releases' },
    { value: 'env_viewer', label: 'env_viewer — read-only' },
  ],
  connection: [
    { value: 'conn_editor', label: 'conn_editor — view & configure' },
    { value: 'conn_viewer', label: 'conn_viewer — read-only' },
  ],
  instance: [
    { value: 'share_editor', label: 'share_editor — view & run' },
    { value: 'share_viewer', label: 'share_viewer — read-only' },
  ],
  secret: [
    { value: 'secret_viewer', label: 'secret_viewer — read metadata' },
  ],
}

function GrantModal({ workspaceId, onClose }: { workspaceId: string; onClose: () => void }) {
  const qc = useQueryClient()
  const [resourceType, setResourceType] = useState<string>('application')
  const [resourceId, setResourceId] = useState('')
  const [relation, setRelation] = useState('app_invoker')
  const [subjectEmail, setSubjectEmail] = useState('')
  const [err, setErr] = useState('')

  const relOptions = RELATIONS_BY_RESOURCE[resourceType] ?? []

  const save = useMutation({
    mutationFn: () =>
      api.post<ResourceGrant>(`/api/v1/workspaces/${workspaceId}/grants`, {
        resource_type: resourceType,
        resource_id: resourceId.trim(),
        relation,
        subject_email: subjectEmail.trim(),
      }),
    onSuccess: () => {
      qc.invalidateQueries({ queryKey: ['workspace-grants'] })
      qc.invalidateQueries({ queryKey: ['authz-check'] })
      onClose()
    },
    onError: (e: Error) => setErr(e.message),
  })

  const valid = resourceId.trim() !== '' && subjectEmail.trim() !== '' && relation !== ''

  return (
    <Modal
      title="Grant fine-grained resource access"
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
            <SwapLabel show={save.isPending ? 'Granting…' : 'Grant access'} options={['Grant access', 'Granting…']} />
          </Button>
        </>
      }
    >
      {err && <Notice tone="warning">{err}</Notice>}
      <p className="text-xs text-sec">
        Grant least-privilege access on a single resource without elevating the user&apos;s workspace-wide role. Persisted grants are mirrored to SpiceDB when enabled.
      </p>
      <div className="grid grid-cols-1 md:grid-cols-2 gap-3">
        <Field label="Resource type">
          <Select
            value={resourceType}
            onChange={(v) => {
              setResourceType(v)
              const next = RELATIONS_BY_RESOURCE[v]?.[0]?.value ?? ''
              setRelation(next)
            }}
            options={[
              { value: 'application', label: 'Application' },
              { value: 'environment', label: 'Environment' },
              { value: 'connection', label: 'Extension connection' },
              { value: 'instance', label: 'Instance' },
              { value: 'secret', label: 'Secret' },
            ]}
          />
        </Field>
        <Field label="Relation">
          <Select value={relation} onChange={setRelation} options={relOptions} />
        </Field>
      </div>
      <div className="grid grid-cols-1 md:grid-cols-2 gap-3">
        <Field label="Resource ID">
          <input
            className={inputCls + ' font-mono'}
            value={resourceId}
            onChange={(e) => setResourceId(e.target.value)}
            placeholder="app_... / env_... / conn_..."
          />
        </Field>
        <Field label="Subject email">
          <input
            className={inputCls}
            value={subjectEmail}
            onChange={(e) => setSubjectEmail(e.target.value)}
            placeholder="alice@company.com"
          />
        </Field>
      </div>
    </Modal>
  )
}

export default function AccessControl({ bare = false, workspaceId }: { bare?: boolean; workspaceId?: string }) {
  const qc = useQueryClient()
  const wsId = workspaceId || currentWorkspace() || ''
  const { allowed: canManage } = useCan('workspace', wsId, 'manage')

  const [grantOpen, setGrantOpen] = useState(false)
  const [revoking, setRevoking] = useState<ResourceGrant | null>(null)
  const [simSubject, setSimSubject] = useState('')
  const [simType, setSimType] = useState<ResourceType>('application')
  const [simResId, setSimResId] = useState('')
  const [simPerm, setSimPerm] = useState<Permission>('invoke')
  const [simResult, setSimResult] = useState<{ allowed: boolean; engine: string } | null>(null)
  const [simErr, setSimErr] = useState('')

  const statusQ = useQuery({
    queryKey: ['authz-status'],
    queryFn: () => api.get<AuthzStatus>('/api/v1/authz/status'),
  })

  const grantsQ = useQuery({
    queryKey: ['workspace-grants', wsId],
    enabled: !!wsId,
    queryFn: () => api.get<{ grants: ResourceGrant[] }>(`/api/v1/workspaces/${wsId}/grants`),
  })

  const simulate = useMutation({
    mutationFn: () =>
      api.post<{ allowed: boolean; engine: string }>(`/api/v1/workspaces/${wsId}/authz/simulate`, {
        subject_id: simSubject.trim(),
        resource_type: simType,
        resource_id: simResId.trim(),
        permission: simPerm,
      }),
    onSuccess: (res) => {
      setSimErr('')
      setSimResult(res)
    },
    onError: (e: Error) => {
      setSimResult(null)
      setSimErr(e.message)
    },
  })

  const status = statusQ.data
  const grants = grantsQ.data?.grants ?? []

  return (
    <div className={bare ? 'space-y-6' : 'max-w-5xl mx-auto space-y-6'}>
      <PageHeader
        title="Access control"
        actions={
          <div className="flex items-center gap-2">
            {status && (
              <span className="inline-flex items-center gap-1.5 px-2.5 py-1 rounded-md border border-line bg-surface text-xs font-mono text-sec">
                <span className={'w-1.5 h-1.5 rounded-full ' + (status.healthy ? 'bg-live' : 'bg-danger')} />
                {status.engine === 'spicedb' ? 'SpiceDB ReBAC' : 'Local ReBAC'}
              </span>
            )}
            <Can resourceType="workspace" resourceId={wsId} permission="manage">
              <Button variant="primary" size="sm" onClick={() => setGrantOpen(true)}>
                Grant access
              </Button>
            </Can>
          </div>
        }
      >
        Fine-grained relationship-based access control (ReBAC) backed by an abstract authorization engine (Local or SpiceDB). Every UI guard and API endpoint enforces deny-by-default checks.
      </PageHeader>

      {grantsQ.error && <Notice tone="warning">{(grantsQ.error as Error).message}</Notice>}

      <div className="space-y-2.5">
        <div>
          <h3 className="text-sm font-medium text-ink">Fine-grained resource grants</h3>
          <p className="text-xs text-sec mt-0.5">Explicit resource-level tuples layered on top of workspace membership roles.</p>
        </div>

        {grants.length === 0 && !grantsQ.isLoading ? (
          <EmptyState
            icon={<ShieldCheck className="w-5 h-5" />}
            title="No resource-level grants yet"
            description="Grant targeted permissions (such as app_invoker or env_deployer) to specific users without promoting their workspace role."
            action={canManage ? <Button variant="primary" size="sm" onClick={() => setGrantOpen(true)}>Grant access</Button> : undefined}
          />
        ) : (
          <div className="border border-line rounded-lg overflow-hidden bg-surface">
            <table className="w-full text-sm">
              <thead>
                <tr className="border-b border-line text-left text-xs text-mute bg-paper/60">
                  <th className="py-2.5 px-4 font-medium">Subject</th>
                  <th className="py-2.5 px-3 font-medium">Resource</th>
                  <th className="py-2.5 px-3 font-medium">Relation</th>
                  <th className="py-2.5 px-3 font-medium">Granted</th>
                  {canManage && <th className="py-2.5 px-4 font-medium text-right">Actions</th>}
                </tr>
              </thead>
              <tbody className="divide-y divide-line">
                {grants.map((g) => (
                  <tr key={g.id} className="hover:bg-paper/40">
                    <td className="py-3 px-4">
                      <div className="font-medium text-ink">{g.subject_name || g.subject_email || g.subject_id}</div>
                      <div className="text-xs font-mono text-mute">{g.subject_email || g.subject_id}</div>
                    </td>
                    <td className="py-3 px-3 font-mono text-xs text-body">
                      <span className="text-mute">{g.resource_type}:</span>{g.resource_id}
                    </td>
                    <td className="py-3 px-3">
                      <span className="inline-flex items-center px-2 py-0.5 rounded text-xs font-mono border border-accent/40 bg-accent/10 text-ink">
                        {g.relation}
                      </span>
                    </td>
                    <td className="py-3 px-3 text-xs text-mute tabular-nums">{fmtTime(g.created_at)}</td>
                    {canManage && (
                      <td className="py-3 px-4 text-right">
                        <Button size="xs" variant="danger" onClick={() => setRevoking(g)}>Revoke</Button>
                      </td>
                    )}
                  </tr>
                ))}
              </tbody>
            </table>
          </div>
        )}
      </div>

      <Can resourceType="workspace" resourceId={wsId} permission="manage">
        <div className="p-4 rounded-lg border border-line bg-surface space-y-3">
          <div>
            <h3 className="text-sm font-medium text-ink">Live permission simulator</h3>
            <p className="text-xs text-sec mt-0.5">Evaluate any Subject × Permission × Resource tuple directly against the active authorization engine.</p>
          </div>
          {simErr && <Notice tone="warning">{simErr}</Notice>}
          <div className="grid grid-cols-1 md:grid-cols-4 gap-3">
            <Field label="Subject user ID">
              <input
                className={inputCls + ' font-mono'}
                value={simSubject}
                onChange={(e) => setSimSubject(e.target.value)}
                placeholder="usr_..."
              />
            </Field>
            <Field label="Resource type">
              <Select
                value={simType}
                onChange={(v) => setSimType(v as ResourceType)}
                options={[
                  { value: 'workspace', label: 'workspace' },
                  { value: 'application', label: 'application' },
                  { value: 'environment', label: 'environment' },
                  { value: 'connection', label: 'connection' },
                  { value: 'instance', label: 'instance' },
                  { value: 'secret', label: 'secret' },
                ]}
              />
            </Field>
            <Field label="Resource ID">
              <input
                className={inputCls + ' font-mono'}
                value={simResId}
                onChange={(e) => setSimResId(e.target.value)}
                placeholder="ws_... / app_..."
              />
            </Field>
            <Field label="Permission">
              <Select
                value={simPerm}
                onChange={(v) => setSimPerm(v as Permission)}
                options={[
                  { value: 'view', label: 'view' },
                  { value: 'invoke', label: 'invoke' },
                  { value: 'run', label: 'run' },
                  { value: 'configure', label: 'configure' },
                  { value: 'deploy', label: 'deploy' },
                  { value: 'manage', label: 'manage' },
                  { value: 'manage_triggers', label: 'manage_triggers' },
                ]}
              />
            </Field>
          </div>
          <div className="flex items-center justify-between gap-3">
            <div>
              {simResult && (
                <span
                  className={
                    'inline-flex items-center gap-1.5 px-2.5 py-1 rounded text-xs font-mono border ' +
                    (simResult.allowed
                      ? 'border-live/50 bg-live/10 text-ink'
                      : 'border-danger/50 bg-danger/10 text-ink')
                  }
                >
                  {simResult.allowed ? 'ALLOWED' : 'DENIED'} · via {simResult.engine}
                </span>
              )}
            </div>
            <Button
              size="sm"
              variant="primary"
              disabled={!simSubject.trim() || !simResId.trim() || simulate.isPending}
              onClick={() => simulate.mutate()}
            >
              <SwapLabel show={simulate.isPending ? 'Checking…' : 'Check permission'} options={['Check permission', 'Checking…']} />
            </Button>
          </div>
        </div>
      </Can>

      {grantOpen && <GrantModal workspaceId={wsId} onClose={() => setGrantOpen(false)} />}

      {revoking && (
        <Confirm
          title="Revoke resource grant"
          confirm="Revoke"
          pending="Revoking…"
          tone="danger"
          action={async () => {
            await api.del(`/api/v1/workspaces/${wsId}/grants/${revoking.id}`)
            qc.invalidateQueries({ queryKey: ['workspace-grants'] })
            qc.invalidateQueries({ queryKey: ['authz-check'] })
            setRevoking(null)
          }}
          onClose={() => setRevoking(null)}
        >
          Revoke <code className="font-mono">{revoking.relation}</code> on <code className="font-mono">{revoking.resource_type}:{revoking.resource_id}</code> from <code className="font-mono">{revoking.subject_email || revoking.subject_id}</code>?
        </Confirm>
      )}
    </div>
  )
}
