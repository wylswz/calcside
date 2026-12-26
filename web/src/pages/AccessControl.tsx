import { useState } from 'react'
import { useMutation, useQuery, useQueryClient } from '@tanstack/react-query'
import { ShieldCheck, UserPlus, X } from 'lucide-react'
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

interface CatalogPermission {
  permission: Permission
  domain: string
  label: string
  description: string
  grant_relation?: string
}

function groupByDomain<T extends { domain: string }>(items: T[]): [string, T[]][] {
  const map = new Map<string, T[]>()
  for (const p of items) {
    const list = map.get(p.domain) ?? []
    list.push(p)
    map.set(p.domain, list)
  }
  return Array.from(map.entries())
}

// Modal for Permission → Users direction: invite/add a user into a specific permission.
function AddUserToPermissionModal({
  workspaceId,
  relation,
  permissionLabel,
  members,
  existingUserIds,
  onClose,
}: {
  workspaceId: string
  relation: string
  permissionLabel: string
  members: MemberItem[]
  existingUserIds: Set<string>
  onClose: () => void
}) {
  const qc = useQueryClient()
  const eligible = members.filter((m) => !existingUserIds.has(m.user_id))
  const [subjectId, setSubjectId] = useState(eligible[0]?.user_id ?? '')
  const [err, setErr] = useState('')

  const save = useMutation({
    mutationFn: () =>
      api.post<ResourceGrant>(`/api/v1/workspaces/${workspaceId}/grants`, {
        resource_type: 'workspace',
        resource_id: workspaceId,
        relation,
        subject_id: subjectId,
      }),
    onSuccess: () => {
      qc.invalidateQueries({ queryKey: ['workspace-grants'] })
      qc.invalidateQueries({ queryKey: ['authz-user'] })
      qc.invalidateQueries({ queryKey: ['authz-me'] })
      qc.invalidateQueries({ queryKey: ['authz-check'] })
      onClose()
    },
    onError: (e: Error) => setErr(e.message),
  })

  return (
    <Modal
      title={`Add user to "${permissionLabel}"`}
      onClose={onClose}
      footer={
        <>
          <ModalCancel />
          <Button
            variant="primary"
            disabled={!subjectId || save.isPending}
            onClick={() => { setErr(''); save.mutate() }}
          >
            <SwapLabel show={save.isPending ? 'Adding…' : 'Add user'} options={['Add user', 'Adding…']} />
          </Button>
        </>
      }
    >
      {err && <Notice tone="warning">{err}</Notice>}
      <p className="text-xs text-sec">
        Assign workspace relation <code className="font-mono">{relation}</code> to grant <strong className="text-ink">{permissionLabel}</strong>.
      </p>
      {eligible.length === 0 ? (
        <Notice tone="neutral">All workspace users already hold this permission grant.</Notice>
      ) : (
        <div className="w-full">
          <Field label="Select user">
            <Select
              value={subjectId}
              onChange={setSubjectId}
              options={eligible.map((m) => ({
                value: m.user_id,
                label: `${m.name || m.email} (${m.email}) — ${m.role}`,
              }))}
            />
          </Field>
        </div>
      )}
    </Modal>
  )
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

export default function AccessControl({ bare = false, workspaceId }: { bare?: boolean; workspaceId?: string }) {
  const qc = useQueryClient()
  const wsId = workspaceId || currentWorkspace() || ''
  const { allowed: canManageGrants } = useCan('workspace', wsId, 'manage_grants')

  // Default to "by-permission" for admins (Permission → Users) or "me" for non-admins.
  const [section, setSection] = useState<'by-permission' | 'by-user' | 'me' | 'simulator'>('by-permission')
  const [selectedUserId, setSelectedUserId] = useState('')
  const [addTarget, setAddTarget] = useState<{ relation: string; label: string } | null>(null)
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

  const catalogQ = useQuery({
    queryKey: ['authz-catalog'],
    queryFn: () => api.get<{ permissions: CatalogPermission[] }>('/api/v1/authz/catalog'),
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

  const grantsQ = useQuery({
    queryKey: ['workspace-grants', wsId],
    enabled: !!wsId,
    queryFn: () => api.get<{ grants: ResourceGrant[] }>(`/api/v1/workspaces/${wsId}/grants`),
  })

  const members = membersQ.data?.members ?? []
  const effectiveUserId = selectedUserId || members[0]?.user_id || myPermsQ.data?.user_id || ''

  const userPermsQ = useQuery({
    queryKey: ['authz-user', wsId, effectiveUserId],
    enabled: !!wsId && !!effectiveUserId && canManageGrants && section === 'by-user',
    queryFn: () => api.get<UserPermissionsView>(`/api/v1/workspaces/${wsId}/authz/users/${effectiveUserId}`),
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
  const catalog = (catalogQ.data?.permissions ?? []).filter((p) => !!p.grant_relation)

  // Group workspace-level grants by relation for the "By permission" view.
  const grantsByRel = new Map<string, ResourceGrant[]>()
  for (const g of grants) {
    if (g.resource_type === 'workspace') {
      const list = grantsByRel.get(g.relation) ?? []
      list.push(g)
      grantsByRel.set(g.relation, list)
    }
  }

  const activeSection = !canManageGrants && (section === 'by-permission' || section === 'by-user') ? 'me' : section

  return (
    <div className={bare ? 'space-y-5' : 'max-w-5xl mx-auto space-y-5'}>
      <PageHeader
        title="Permissions"
        actions={
          status ? (
            <span className="inline-flex items-center gap-1.5 px-2.5 py-1 rounded-md border border-line bg-surface text-xs font-mono text-sec">
              <span className={'w-1.5 h-1.5 rounded-full ' + (status.healthy ? 'bg-live' : 'bg-danger')} />
              {status.engine === 'spicedb' ? 'SpiceDB ReBAC' : 'Local ReBAC'}
            </span>
          ) : undefined
        }
      >
        Bidirectional fine-grained permission management: invite users directly into any permission, or select a user to manage all of their permissions. Individual resources default to private and can be shared from each resource.
      </PageHeader>

      <div className="flex items-center gap-1 border-b border-line">
        {canManageGrants && (
          <button
            type="button"
            onClick={() => setSection('by-permission')}
            className={
              'px-3 py-2 text-xs font-medium border-b-2 -mb-px cursor-pointer ' +
              (activeSection === 'by-permission' ? 'border-accent text-ink' : 'border-transparent text-sec hover:text-ink')
            }
          >
            By permission
          </button>
        )}
        {canManageGrants && (
          <button
            type="button"
            onClick={() => setSection('by-user')}
            className={
              'px-3 py-2 text-xs font-medium border-b-2 -mb-px cursor-pointer ' +
              (activeSection === 'by-user' ? 'border-accent text-ink' : 'border-transparent text-sec hover:text-ink')
            }
          >
            By user
          </button>
        )}
        <button
          type="button"
          onClick={() => setSection('me')}
          className={
            'px-3 py-2 text-xs font-medium border-b-2 -mb-px cursor-pointer ' +
            (activeSection === 'me' ? 'border-accent text-ink' : 'border-transparent text-sec hover:text-ink')
          }
        >
          My permissions
        </button>
        <button
          type="button"
          onClick={() => setSection('simulator')}
          className={
            'px-3 py-2 text-xs font-medium border-b-2 -mb-px cursor-pointer ' +
            (activeSection === 'simulator' ? 'border-accent text-ink' : 'border-transparent text-sec hover:text-ink')
          }
        >
          Grants & simulator ({grants.length})
        </button>
      </div>

      {/* Direction 1: Permission -> Users */}
      {activeSection === 'by-permission' && canManageGrants && (
        <div className="space-y-3">
          {groupByDomain(catalog).map(([domain, items]) => (
            <div key={domain} className="border border-line rounded-lg overflow-hidden bg-surface">
              <div className="px-4 py-2 bg-paper/60 border-b border-line text-xs font-medium text-ink">
                {domain}
              </div>
              <div className="divide-y divide-line">
                {items.map((item) => {
                  const rel = item.grant_relation!
                  const assigned = grantsByRel.get(rel) ?? []
                  return (
                    <div key={item.permission} className="px-4 py-3 flex flex-col sm:flex-row sm:items-center justify-between gap-3">
                      <div className="min-w-0 space-y-1.5">
                        <div className="flex items-center gap-2">
                          <span className="text-sm font-medium text-ink">{item.label}</span>
                          <code className="text-[11px] font-mono text-mute">{rel}</code>
                        </div>
                        <div className="text-xs text-sec">{item.description}</div>
                        <div className="flex flex-wrap items-center gap-1.5 pt-0.5">
                          {assigned.length === 0 ? (
                            <span className="text-[11px] text-mute">No delegated users (workspace role defaults only)</span>
                          ) : (
                            assigned.map((g) => (
                              <span
                                key={g.id}
                                className="inline-flex items-center gap-1.5 px-2 py-0.5 rounded-full text-xs border border-accent/40 bg-accent/10 text-ink"
                              >
                                <button
                                  type="button"
                                  className="hover:underline cursor-pointer"
                                  title="Inspect this user's permissions"
                                  onClick={() => {
                                    setSelectedUserId(g.subject_id)
                                    setSection('by-user')
                                  }}
                                >
                                  {g.subject_name || g.subject_email || g.subject_id}
                                </button>
                                <button
                                  type="button"
                                  aria-label={`Revoke ${rel} from ${g.subject_email || g.subject_id}`}
                                  className="text-mute hover:text-ink cursor-pointer"
                                  onClick={() => setRevoking(g)}
                                >
                                  <X className="w-3 h-3" />
                                </button>
                              </span>
                            ))
                          )}
                        </div>
                      </div>
                      <div className="shrink-0">
                        <Button
                          size="xs"
                          onClick={() => setAddTarget({ relation: rel, label: item.label })}
                        >
                          <span className="inline-flex items-center gap-1">
                            <UserPlus className="w-3 h-3" />
                            Add user
                          </span>
                        </Button>
                      </div>
                    </div>
                  )
                })}
              </div>
            </div>
          ))}
        </div>
      )}

      {/* Direction 2: User -> Permissions */}
      {activeSection === 'by-user' && canManageGrants && (
        <div className="space-y-4">
          {toggleErr && <Notice tone="warning">{toggleErr}</Notice>}
          <div className="p-3.5 rounded-lg border border-line bg-surface flex flex-wrap items-end justify-between gap-3">
            <div className="min-w-[260px] flex-1">
              <Field label="Select user to manage permissions">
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

      {/* Self-inspection: My permissions */}
      {activeSection === 'me' && myPermsQ.data && (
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

      {/* Grants ledger & Live Simulator */}
      {activeSection === 'simulator' && (
        <div className="space-y-5">
          {grantsQ.error && <Notice tone="warning">{(grantsQ.error as Error).message}</Notice>}
          {grants.length === 0 && !grantsQ.isLoading ? (
            <EmptyState
              icon={<ShieldCheck className="w-5 h-5" />}
              title="No explicit grants yet"
              description="Use By permission, By user, or the Share button on any resource to grant fine-grained access."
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

      {addTarget && (
        <AddUserToPermissionModal
          workspaceId={wsId}
          relation={addTarget.relation}
          permissionLabel={addTarget.label}
          members={members}
          existingUserIds={new Set((grantsByRel.get(addTarget.relation) ?? []).map((g) => g.subject_id))}
          onClose={() => setAddTarget(null)}
        />
      )}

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
