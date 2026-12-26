import { useState } from 'react'
import { useMutation, useQuery, useQueryClient } from '@tanstack/react-query'
import { Globe, Lock, Users } from 'lucide-react'
import { api } from '../api'
import { ResourceType } from '../authz'
import { Button, Confirm, Field, Modal, Notice, SwapLabel } from './ui'
import { Select } from '../ui/core'

interface ResourceGrant {
  id: string
  resource_type: ResourceType
  resource_id: string
  relation: string
  subject_id: string
  subject_email?: string
  subject_name?: string
}

interface ResourceSharingView {
  resource_type: ResourceType
  resource_id: string
  workspace_id: string
  owner_id: string
  visibility: 'private' | 'workspace' | 'public'
  can_manage_sharing: boolean
  grants: ResourceGrant[]
}

interface MemberItem {
  user_id: string
  email: string
  name: string
  role: string
}

const SHARE_RELATIONS: Record<string, { value: string; label: string }[]> = {
  application: [
    { value: 'app_viewer', label: 'Viewer (read-only)' },
    { value: 'app_invoker', label: 'Invoker (view & invoke)' },
    { value: 'app_developer', label: 'Developer (edit & test, no publish)' },
    { value: 'app_releaser', label: 'Releaser (publish & deploy)' },
    { value: 'app_admin', label: 'Admin (full control)' },
  ],
  environment: [
    { value: 'env_viewer', label: 'Viewer (read-only)' },
    { value: 'env_deployer', label: 'Deployer (deploy releases)' },
    { value: 'env_admin', label: 'Admin (configure env)' },
  ],
  connection: [
    { value: 'conn_viewer', label: 'Viewer (metadata)' },
    { value: 'conn_user', label: 'User (bind in apps)' },
    { value: 'conn_admin', label: 'Admin (manage secrets/OAuth)' },
  ],
  instance: [
    { value: 'share_viewer', label: 'Viewer (read-only)' },
    { value: 'share_editor', label: 'Editor (run & edit)' },
  ],
  secret: [
    { value: 'secret_viewer', label: 'Viewer (metadata)' },
    { value: 'secret_user', label: 'User (reference in specs)' },
    { value: 'secret_admin', label: 'Admin (rotate & delete)' },
  ],
}

export function ResourceShareModal({
  resourceType,
  resourceId,
  resourceName,
  workspaceId,
  onClose,
}: {
  resourceType: ResourceType
  resourceId: string
  resourceName: string
  workspaceId: string
  onClose: () => void
}) {
  const qc = useQueryClient()
  const relOptions = SHARE_RELATIONS[resourceType] ?? [{ value: 'view', label: 'Viewer' }]
  const [selectedUserId, setSelectedUserId] = useState('')
  const [relation, setRelation] = useState(relOptions[0]?.value ?? '')
  const [err, setErr] = useState('')
  const [revoking, setRevoking] = useState<ResourceGrant | null>(null)

  const shareQ = useQuery({
    queryKey: ['resource-sharing', resourceType, resourceId],
    queryFn: () => api.get<ResourceSharingView>(`/api/v1/resources/${resourceType}/${resourceId}/sharing`),
  })

  const membersQ = useQuery({
    queryKey: ['members', workspaceId],
    enabled: !!workspaceId,
    queryFn: () => api.get<{ members: MemberItem[] }>(`/api/v1/workspaces/${workspaceId}/members`),
  })

  const setVis = useMutation({
    mutationFn: (visibility: 'private' | 'workspace' | 'public') =>
      api.put<ResourceSharingView>(`/api/v1/resources/${resourceType}/${resourceId}/visibility`, { visibility }),
    onSuccess: () => {
      setErr('')
      qc.invalidateQueries({ queryKey: ['resource-sharing', resourceType, resourceId] })
      qc.invalidateQueries({ queryKey: ['authz-check'] })
    },
    onError: (e: Error) => setErr(e.message),
  })

  const addShare = useMutation({
    mutationFn: () =>
      api.post<ResourceGrant>(`/api/v1/resources/${resourceType}/${resourceId}/shares`, {
        subject_id: selectedUserId,
        relation,
      }),
    onSuccess: () => {
      setErr('')
      setSelectedUserId('')
      qc.invalidateQueries({ queryKey: ['resource-sharing', resourceType, resourceId] })
      qc.invalidateQueries({ queryKey: ['workspace-grants'] })
      qc.invalidateQueries({ queryKey: ['authz-check'] })
    },
    onError: (e: Error) => setErr(e.message),
  })

  const data = shareQ.data
  const members = membersQ.data?.members ?? []
  const canManage = data?.can_manage_sharing ?? false
  const visibility = data?.visibility ?? 'private'

  const visChoices: { id: 'private' | 'workspace' | 'public'; label: string; desc: string; icon: JSX.Element }[] = [
    {
      id: 'private',
      label: 'Private (default)',
      desc: 'Only the creator and explicitly invited users can access.',
      icon: <Lock className="w-3.5 h-3.5" />,
    },
    {
      id: 'workspace',
      label: 'Workspace',
      desc: 'Open to all workspace members according to their role.',
      icon: <Users className="w-3.5 h-3.5" />,
    },
    {
      id: 'public',
      label: 'Open / Public',
      desc: 'Open read/invoke access across authorized callers.',
      icon: <Globe className="w-3.5 h-3.5" />,
    },
  ]

  return (
    <Modal
      title={`Share · ${resourceName}`}
      onClose={onClose}
      wide
      footer={<Button size="sm" onClick={onClose}>Done</Button>}
    >
      <div className="space-y-4">
        {err && <Notice tone="warning">{err}</Notice>}
        {shareQ.error && <Notice tone="warning">{(shareQ.error as Error).message}</Notice>}

        <div className="space-y-2">
          <div className="text-xs font-medium text-ink">Access visibility</div>
          <div className="grid grid-cols-1 md:grid-cols-3 gap-2">
            {visChoices.map((c) => {
              const active = visibility === c.id
              return (
                <button
                  key={c.id}
                  type="button"
                  disabled={!canManage || setVis.isPending}
                  onClick={() => setVis.mutate(c.id)}
                  className={
                    'p-3 rounded-lg border text-left space-y-1 cursor-pointer ' +
                    (active
                      ? 'border-accent bg-accent/10 text-ink'
                      : 'border-line bg-surface text-sec hover:border-line-strong')
                  }
                >
                  <div className="flex items-center gap-1.5 text-xs font-medium text-ink">
                    {c.icon}
                    <span>{c.label}</span>
                  </div>
                  <div className="text-[11px] text-sec leading-snug">{c.desc}</div>
                </button>
              )
            })}
          </div>
        </div>

        {canManage && (
          <div className="p-3.5 rounded-lg border border-line bg-paper/50 space-y-2.5">
            <div className="text-xs font-medium text-ink">Share with a specific user</div>
            <div className="flex flex-col sm:flex-row sm:items-end gap-2.5">
              <div className="flex-1 min-w-0">
                <Field label="User">
                  <Select
                    value={selectedUserId}
                    onChange={setSelectedUserId}
                    options={[
                      { value: '', label: 'Select a workspace user…' },
                      ...members.map((m) => ({
                        value: m.user_id,
                        label: `${m.name || m.email} (${m.email})`,
                      })),
                    ]}
                  />
                </Field>
              </div>
              <div className="flex-1 min-w-0">
                <Field label="Access level">
                  <Select value={relation} onChange={setRelation} options={relOptions} />
                </Field>
              </div>
              <div className="shrink-0">
                <Button
                  variant="primary"
                  size="sm"
                  disabled={!selectedUserId || !relation || addShare.isPending}
                  onClick={() => addShare.mutate()}
                >
                  <SwapLabel show={addShare.isPending ? 'Sharing…' : 'Share'} options={['Share', 'Sharing…']} />
                </Button>
              </div>
            </div>
          </div>
        )}

        <div className="space-y-2">
          <div className="text-xs font-medium text-sec">
            Explicitly shared users ({data?.grants.length ?? 0})
          </div>
          {(data?.grants.length ?? 0) === 0 ? (
            <div className="p-4 rounded-lg border border-dashed border-line text-center text-xs text-mute">
              No individual user shares yet.
            </div>
          ) : (
            <div className="border border-line rounded-lg overflow-hidden bg-surface divide-y divide-line">
              {data!.grants.map((g) => (
                <div key={g.id} className="px-3.5 py-2.5 flex items-center justify-between gap-3">
                  <div className="min-w-0">
                    <div className="text-sm font-medium text-ink">{g.subject_name || g.subject_email || g.subject_id}</div>
                    <div className="text-xs font-mono text-mute">{g.subject_email || g.subject_id}</div>
                  </div>
                  <div className="flex items-center gap-2">
                    <span className="px-2 py-0.5 rounded text-xs font-mono border border-accent/40 bg-accent/10 text-ink">
                      {g.relation}
                    </span>
                    {canManage && (
                      <Button size="xs" variant="danger" onClick={() => setRevoking(g)}>Revoke</Button>
                    )}
                  </div>
                </div>
              ))}
            </div>
          )}
        </div>
      </div>

      {revoking && (
        <Confirm
          title="Revoke resource share"
          confirm="Revoke"
          pending="Revoking…"
          tone="danger"
          action={async () => {
            await api.del(`/api/v1/resources/${resourceType}/${resourceId}/shares/${revoking.id}`)
            qc.invalidateQueries({ queryKey: ['resource-sharing', resourceType, resourceId] })
            qc.invalidateQueries({ queryKey: ['workspace-grants'] })
            qc.invalidateQueries({ queryKey: ['authz-check'] })
            setRevoking(null)
          }}
          onClose={() => setRevoking(null)}
        >
          Remove <code className="font-mono">{revoking.subject_email || revoking.subject_id}</code>&apos;s <code className="font-mono">{revoking.relation}</code> access to {resourceName}?
        </Confirm>
      )}
    </Modal>
  )
}
