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

interface EffectivePermission {
  permission: Permission
  domain: string
  label: string
  description: string
  grant_relation?: string
  allowed: boolean
}

interface UserPermissionsView {
  workspace_id: string
  user_id: string
  email?: string
  name?: string
  role: string
  engine: string
  permissions: EffectivePermission[]
  grants: ResourceGrant[]
}

interface MemberItem {
  user_id: string
  email: string
  name: string
  role: string
}

interface AuthzStatus {
  engine: string
  healthy: boolean
}

const RELATIONS_BY_RESOURCE: Record<string, { value: string; label: string }[]> = {
  workspace: [
    { value: 'iam_admin', label: 'iam_admin — manage user permissions, members & API keys' },
    { value: 'env_admin', label: 'env_admin — create, edit & delete environments' },
    { value: 'compute_admin', label: 'compute_admin — manage workspace compute quota' },
    { value: 'app_creator', label: 'app_creator — create new applications' },
    { value: 'notebook_creator', label: 'notebook_creator — create new notebooks / instances' },
    { value: 'release_manager', label: 'release_manager — publish & deploy releases' },
    { value: 'sec_admin', label: 'sec_admin — manage workspace secrets' },
    { value: 'ext_admin', label: 'ext_admin — manage extensions & connections' },
    { value: 'llm_admin', label: 'llm_admin — manage LLM providers' },
    { value: 'policy_admin', label: 'policy_admin — manage Rego policies' },
    { value: 'module_admin', label: 'module_admin — manage shared modules' },
    { value: 'approver', label: 'approver — resolve human-in-the-loop interrupts' },
    { value: 'auditor', label: 'auditor — view audit logs' },
  ],
  application: [
    { value: 'app_invoker', label: 'app_invoker — view & invoke only' },
    { value: 'app_developer', label: 'app_developer — edit & test (cannot publish)' },
    { value: 'app_releaser', label: 'app_releaser — publish, deploy & manage triggers' },
    { value: 'app_admin', label: 'app_admin — full control including delete' },
    { value: 'app_viewer', label: 'app_viewer — read-only' },
  ],
  environment: [
    { value: 'env_deployer', label: 'env_deployer — view & deploy releases' },
    { value: 'env_admin', label: 'env_admin — configure env vars & allowed engines' },
    { value: 'env_viewer', label: 'env_viewer — read-only' },
  ],
  connection: [
    { value: 'conn_user', label: 'conn_user — bind in applications' },
    { value: 'conn_admin', label: 'conn_admin — manage secrets & OAuth' },
    { value: 'conn_viewer', label: 'conn_viewer — read-only' },
  ],
  secret: [
    { value: 'secret_user', label: 'secret_user — reference in specs' },
    { value: 'secret_admin', label: 'secret_admin — rotate & delete' },
    { value: 'secret_viewer', label: 'secret_viewer — metadata only' },
  ],
  instance: [
    { value: 'share_editor', label: 'share_editor — view, run & write files' },
    { value: 'share_viewer', label: 'share_viewer — read-only' },
  ],
}

function groupByDomain(perms: EffectivePermission[]): [string, EffectivePermission[]][] {
  const map = new Map<string, EffectivePermission[]>()
  for (const p of perms) {
    const list = map.get(p.domain) ?? []
    list.push(p)
    map.set(p.domain, list)
  }
  return Array.from(map.entries())
}

function PermissionMatrixTable({
  view,
  canToggle,
  onToggleGrant,
  busyRel,
}: {
  view: UserPermissionsView
  canToggle?: boolean
  onToggleGrant?: (rel: string, existingGrant?: ResourceGrant) => void
  busyRel?: string
}) {
  const groups = groupByDomain(view.permissions)
  const wsGrantsByRel = new Map<string, ResourceGrant>()
  for (const g of view.grants) {
    if (g.resource_type === 'workspace') {
      wsGrantsByRel.set(g.relation, g)
    }
  }

  return (
    <div className="space-y-3">
      {groups.map(([domain, items]) => (
        <div key={domain} className="border border-line rounded-lg overflow-hidden bg-surface">
          <div className="px-4 py-2 bg-paper/60 border-b border-line flex items-center justify-between">
            <span className="text-xs font-medium text-ink">{domain}</span>
            <span className="text-[11px] font-mono text-mute tabular-nums">
              {items.filter((i) => i.allowed).length} / {items.length} allowed
            </span>
          </div>
          <div className="divide-y divide-line">
            {items.map((item) => {
              const explicit = item.grant_relation ? wsGrantsByRel.get(item.grant_relation) : undefined
              const isBusy = !!busyRel && busyRel === item.grant_relation
              return (
                <div key={item.permission} className="px-4 py-2.5 flex items-center justify-between gap-4">
                  <div className="min-w-0">
                    <div className="flex items-center gap-2">
                      <span className="text-sm font-medium text-ink">{item.label}</span>
                      <code className="text-[11px] font-mono text-mute">{item.permission}</code>
                      {explicit && (
                        <span className="px-1.5 py-0.5 rounded text-[10px] font-mono border border-accent/40 bg-accent/10 text-ink">
                          via {explicit.relation}
                        </span>
                      )}
                    </div>
                    <div className="text-xs text-sec mt-0.5">{item.description}</div>
                  </div>
                  <div className="flex items-center gap-2 shrink-0">
                    <span
                      className={
                        'inline-flex items-center px-2 py-0.5 rounded text-xs font-mono border ' +
                        (item.allowed
                          ? 'border-live/50 bg-live/10 text-ink'
                          : 'border-line bg-paper text-mute')
                      }
                    >
                      {item.allowed ? 'Allowed' : 'Denied'}
                    </span>
                    {canToggle && onToggleGrant && item.grant_relation && (
                      explicit ? (
                        <Button
                          size="xs"
                          variant="danger"
                          disabled={isBusy}
                          onClick={() => onToggleGrant(item.grant_relation!, explicit)}
                        >
                          <SwapLabel show={isBusy ? 'Revoking…' : 'Revoke'} options={['Revoke', 'Revoking…']} />
                        </Button>
                      ) : !item.allowed ? (
                        <Button
                          size="xs"
                          disabled={isBusy}
                          onClick={() => onToggleGrant(item.grant_relation!, undefined)}
                        >
                          <SwapLabel show={isBusy ? 'Granting…' : 'Grant'} options={['Grant', 'Granting…']} />
                        </Button>
                      ) : null
                    )}
                  </div>
                </div>
              )
            })}
          </div>
        </div>
      ))}
    </div>
  )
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
        resource_id: resourceType === 'workspace' ? workspaceId : resourceId.trim(),
        relation,
        subject_email: subjectEmail.trim(),
      }),
    onSuccess: () => {
      qc.invalidateQueries({ queryKey: ['workspace-grants'] })
      qc.invalidateQueries({ queryKey: ['authz-me'] })
      qc.invalidateQueries({ queryKey: ['authz-user'] })
      qc.invalidateQueries({ queryKey: ['authz-check'] })
      onClose()
    },
    onError: (e: Error) => setErr(e.message),
  })

  const valid =
    (resourceType === 'workspace' || resourceId.trim() !== '') &&
    subjectEmail.trim() !== '' &&
    relation !== ''

  return (
    <Modal
      title="Grant fine-grained permission"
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
        Delegate workspace-level administration (such as <code className="font-mono">iam_admin</code>, <code className="font-mono">env_admin</code>, <code className="font-mono">compute_admin</code>) or single-resource permissions without elevating the user&apos;s workspace role.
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
              { value: 'workspace', label: 'Workspace (delegated capability)' },
              { value: 'application', label: 'Application' },
              { value: 'environment', label: 'Environment' },
              { value: 'connection', label: 'Extension connection' },
              { value: 'secret', label: 'Secret' },
              { value: 'instance', label: 'Instance / Notebook' },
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
            value={resourceType === 'workspace' ? workspaceId : resourceId}
            disabled={resourceType === 'workspace'}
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
  const { allowed: canManageGrants } = useCan('workspace', wsId, 'manage_grants')

  const [section, setSection] = useState<'me' | 'users' | 'grants'>('me')
  const [selectedUserId, setSelectedUserId] = useState('')
  const [grantOpen, setGrantOpen] = useState(false)
  const [revoking, setRevoking] = useState<ResourceGrant | null>(null)
  const [busyRel, setBusyRel] = useState('')
  const [toggleErr, setToggleErr] = useState('')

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

  const myPermsQ = useQuery({
    queryKey: ['authz-me', wsId],
    enabled: !!wsId,
    queryFn: () => api.get<UserPermissionsView>(`/api/v1/workspaces/${wsId}/authz/me`),
  })

  const membersQ = useQuery({
    queryKey: ['members', wsId],
    enabled: !!wsId && canManageGrants,
    queryFn: () => api.get<{ members: MemberItem[] }>(`/api/v1/workspaces/${wsId}/members`),
  })

  const members = membersQ.data?.members ?? []
  const effectiveUserId = selectedUserId || members[0]?.user_id || myPermsQ.data?.user_id || ''

  const userPermsQ = useQuery({
    queryKey: ['authz-user', wsId, effectiveUserId],
    enabled: !!wsId && !!effectiveUserId && canManageGrants && section === 'users',
    queryFn: () => api.get<UserPermissionsView>(`/api/v1/workspaces/${wsId}/authz/users/${effectiveUserId}`),
  })

  const grantsQ = useQuery({
    queryKey: ['workspace-grants', wsId],
    enabled: !!wsId,
    queryFn: () => api.get<{ grants: ResourceGrant[] }>(`/api/v1/workspaces/${wsId}/grants`),
  })

  const toggleGrant = useMutation({
    mutationFn: async ({ rel, existing }: { rel: string; existing?: ResourceGrant }) => {
      setBusyRel(rel)
      if (existing) {
        await api.del(`/api/v1/workspaces/${wsId}/grants/${existing.id}`)
      } else {
        await api.post(`/api/v1/workspaces/${wsId}/grants`, {
          resource_type: 'workspace',
          resource_id: wsId,
          relation: rel,
          subject_id: effectiveUserId,
        })
      }
    },
    onSuccess: () => {
      setToggleErr('')
      setBusyRel('')
      qc.invalidateQueries({ queryKey: ['workspace-grants'] })
      qc.invalidateQueries({ queryKey: ['authz-user'] })
      qc.invalidateQueries({ queryKey: ['authz-me'] })
      qc.invalidateQueries({ queryKey: ['authz-check'] })
    },
    onError: (e: Error) => {
      setBusyRel('')
      setToggleErr(e.message)
    },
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
    <div className={bare ? 'space-y-5' : 'max-w-5xl mx-auto space-y-5'}>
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
            <Can resourceType="workspace" resourceId={wsId} permission="manage_grants">
              <Button variant="primary" size="sm" onClick={() => setGrantOpen(true)}>
                Grant access
              </Button>
            </Can>
          </div>
        }
      >
        Fine-grained 11-domain ReBAC access control. Every user can inspect their own effective permissions; users with <code className="font-mono">manage_grants</code> can delegate and audit permissions for any workspace member.
      </PageHeader>

      <div className="flex items-center gap-1 border-b border-line">
        <button
          type="button"
          onClick={() => setSection('me')}
          className={
            'px-3 py-2 text-xs font-medium border-b-2 -mb-px cursor-pointer ' +
            (section === 'me' ? 'border-accent text-ink' : 'border-transparent text-sec hover:text-ink')
          }
        >
          My permissions
        </button>
        {canManageGrants && (
          <button
            type="button"
            onClick={() => setSection('users')}
            className={
              'px-3 py-2 text-xs font-medium border-b-2 -mb-px cursor-pointer ' +
              (section === 'users' ? 'border-accent text-ink' : 'border-transparent text-sec hover:text-ink')
            }
          >
            Manage user permissions
          </button>
        )}
        <button
          type="button"
          onClick={() => setSection('grants')}
          className={
            'px-3 py-2 text-xs font-medium border-b-2 -mb-px cursor-pointer ' +
            (section === 'grants' ? 'border-accent text-ink' : 'border-transparent text-sec hover:text-ink')
          }
        >
          All grants ({grants.length})
        </button>
      </div>

      {section === 'me' && myPermsQ.data && (
        <div className="space-y-4">
          <div className="p-3.5 rounded-lg border border-line bg-surface flex flex-wrap items-center justify-between gap-3">
            <div>
              <div className="text-sm font-medium text-ink">{myPermsQ.data.name || myPermsQ.data.email || myPermsQ.data.user_id}</div>
              <div className="text-xs font-mono text-mute">{myPermsQ.data.email || myPermsQ.data.user_id}</div>
            </div>
            <div className="flex items-center gap-2">
              <span className="px-2 py-0.5 rounded text-xs font-mono border border-accent/40 bg-accent/10 text-ink">
                role: {myPermsQ.data.role || 'member'}
              </span>
              <span className="px-2 py-0.5 rounded text-xs font-mono border border-line bg-paper text-sec tabular-nums">
                {myPermsQ.data.permissions.filter((p) => p.allowed).length} / {myPermsQ.data.permissions.length} permissions active
              </span>
            </div>
          </div>
          <PermissionMatrixTable view={myPermsQ.data} />
        </div>
      )}

      {section === 'users' && canManageGrants && (
        <div className="space-y-4">
          {toggleErr && <Notice tone="warning">{toggleErr}</Notice>}
          <div className="p-3.5 rounded-lg border border-line bg-surface flex flex-wrap items-end justify-between gap-3">
            <div className="min-w-[260px] flex-1">
              <Field label="Select workspace member">
                <Select
                  value={effectiveUserId}
                  onChange={setSelectedUserId}
                  options={members.map((m) => ({
                    value: m.user_id,
                    label: `${m.name || m.email} (${m.email}) — ${m.role}`,
                  }))}
                />
              </Field>
            </div>
            {userPermsQ.data && (
              <div className="text-xs font-mono text-sec pb-2 tabular-nums">
                {userPermsQ.data.permissions.filter((p) => p.allowed).length} / {userPermsQ.data.permissions.length} allowed · {userPermsQ.data.grants.length} explicit grants
              </div>
            )}
          </div>
          {userPermsQ.data && (
            <PermissionMatrixTable
              view={userPermsQ.data}
              canToggle={canManageGrants}
              busyRel={busyRel}
              onToggleGrant={(rel, existing) => toggleGrant.mutate({ rel, existing })}
            />
          )}
        </div>
      )}

      {section === 'grants' && (
        <div className="space-y-5">
          {grantsQ.error && <Notice tone="warning">{(grantsQ.error as Error).message}</Notice>}
          {grants.length === 0 && !grantsQ.isLoading ? (
            <EmptyState
              icon={<ShieldCheck className="w-5 h-5" />}
              title="No explicit grants yet"
              description="Delegate workspace capabilities (such as iam_admin, env_admin, compute_admin) or single-resource permissions."
              action={canManageGrants ? <Button variant="primary" size="sm" onClick={() => setGrantOpen(true)}>Grant access</Button> : undefined}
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
                    {canManageGrants && <th className="py-2.5 px-4 font-medium text-right">Actions</th>}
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
                      {canManageGrants && (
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

          <Can resourceType="workspace" resourceId={wsId} permission="manage_grants">
            <div className="p-4 rounded-lg border border-line bg-surface space-y-3">
              <div>
                <h3 className="text-sm font-medium text-ink">Live permission simulator</h3>
                <p className="text-xs text-sec mt-0.5">Verify any Subject × Permission × Resource tuple directly against the active authorization engine.</p>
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
                      { value: 'manage_grants', label: 'manage_grants' },
                      { value: 'manage_environments', label: 'manage_environments' },
                      { value: 'manage_compute_quota', label: 'manage_compute_quota' },
                      { value: 'create_application', label: 'create_application' },
                      { value: 'create_instance', label: 'create_instance' },
                      { value: 'publish', label: 'publish' },
                      { value: 'deploy', label: 'deploy' },
                      { value: 'invoke', label: 'invoke' },
                      { value: 'manage_secrets', label: 'manage_secrets' },
                      { value: 'manage_connections', label: 'manage_connections' },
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
        </div>
      )}

      {grantOpen && <GrantModal workspaceId={wsId} onClose={() => setGrantOpen(false)} />}

      {revoking && (
        <Confirm
          title="Revoke permission grant"
          confirm="Revoke"
          pending="Revoking…"
          tone="danger"
          action={async () => {
            await api.del(`/api/v1/workspaces/${wsId}/grants/${revoking.id}`)
            qc.invalidateQueries({ queryKey: ['workspace-grants'] })
            qc.invalidateQueries({ queryKey: ['authz-user'] })
            qc.invalidateQueries({ queryKey: ['authz-me'] })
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
