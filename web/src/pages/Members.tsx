import { useState } from 'react'
import { useQuery, useMutation, useQueryClient } from '@tanstack/react-query'
import { api, setWorkspace, Workspace } from '../api'
import { Button, Confirm, inputCls, Notice, Loading, SwapLabel } from '../components/ui'
import { Select } from '../ui/core'

interface Member { user_id: string; email: string; name?: string; role: string }
interface Change { id: string; by_user_id: string; change: string; user_id?: string; instance_id?: string; role?: string; created_at: string }

const CHANGE_LABEL: Record<string, string> = {
  member_added: 'Added member', role_changed: 'Changed role', member_removed: 'Removed member',
  share_added: 'Shared instance', share_removed: 'Unshared instance', renamed: 'Renamed workspace',
}

const ROLE_OPTIONS = [
  { value: 'viewer', label: 'Viewer' },
  { value: 'editor', label: 'Editor' },
  { value: 'owner', label: 'Owner' },
]
const roleLabel = (r: string) => ROLE_OPTIONS.find((o) => o.value === r)?.label ?? r

export default function Members({ ws }: { ws: Workspace }) {
  const qc = useQueryClient()
  const [email, setEmail] = useState('')
  const [role, setRole] = useState('viewer')
  const [removing, setRemoving] = useState<Member | null>(null)
  const isOwner = ws.role === 'owner'
  const meQ = useQuery({ queryKey: ['me'], queryFn: () => api.get<{ user: { id: string } }>('/api/v1/me') })
  const myID = meQ.data?.user.id
  const membersQ = useQuery({
    queryKey: ['members', ws.id], enabled: !ws.personal,
    queryFn: () => api.get<{ members: Member[] }>(`/api/v1/workspaces/${ws.id}/members`),
  })
  const changesQ = useQuery({
    queryKey: ['changes', ws.id], enabled: isOwner && !ws.personal,
    queryFn: () => api.get<{ changes: Change[] }>(`/api/v1/workspaces/${ws.id}/changes`),
  })
  const bump = () => Promise.all([
    qc.invalidateQueries({ queryKey: ['members', ws.id] }),
    qc.invalidateQueries({ queryKey: ['changes', ws.id] }),
  ])
  const add = useMutation({ mutationFn: () => api.post(`/api/v1/workspaces/${ws.id}/members`, { email, role }), onSuccess: () => { setEmail(''); return bump() } })
  const setRoleM = useMutation({ mutationFn: (p: { uid: string; role: string }) => api.put(`/api/v1/workspaces/${ws.id}/members/${p.uid}`, { role: p.role }), onSuccess: bump })
  const remove = useMutation({ mutationFn: (uid: string) => api.del(`/api/v1/workspaces/${ws.id}/members/${uid}`), onSuccess: bump })

  const bar = <div className="ws-pane-bar"><span className="ws-pane-title">Members</span></div>
  if (ws.personal) return <div>{bar}<Notice>Personal workspaces have one member.</Notice></div>
  const err = (add.error || setRoleM.error) as Error | null
  const members = membersQ.data?.members ?? []

  return (
    <div>
      {bar}
      {err && <Notice tone="warning">{err.message}</Notice>}
      {membersQ.isLoading && <Loading />}
      <div className="tbl-wrap mb-4">
        <table className="tbl">
          <thead><tr><th>Member</th><th>Role</th><th /></tr></thead>
          <tbody>
            {members.map((m) => (
              <tr key={m.user_id} className="row-hover">
                <td className="text-ink">{m.name || m.email}{m.name ? <span className="text-sec"> · {m.email}</span> : ''}</td>
                <td>
                  {isOwner && m.user_id !== myID
                    ? <Select
                        ariaLabel={`Role for ${m.name || m.email}`}
                        size="sm"
                        className="w-28"
                        value={m.role}
                        onChange={(r) => setRoleM.mutate({ uid: m.user_id, role: r })}
                        options={ROLE_OPTIONS}
                      />
                    : <span className="text-xs text-sec">{roleLabel(m.role)}</span>}
                </td>
                <td className="whitespace-nowrap text-right">
                  {(isOwner || m.user_id === myID) && <Button size="sm" variant="danger" onClick={() => setRemoving(m)}>{m.user_id === myID ? 'Leave…' : 'Remove…'}</Button>}
                </td>
              </tr>
            ))}
          </tbody>
        </table>
      </div>
      {isOwner && (
        <div className="flex max-w-lg items-center gap-2">
          <input className={inputCls + ' min-w-0 flex-1'} aria-label="Member email" placeholder="Member email (must have signed in once)" value={email} onChange={(e) => setEmail(e.target.value)} />
          <Select
            ariaLabel="Role"
            className="w-28 shrink-0"
            value={role}
            onChange={setRole}
            options={ROLE_OPTIONS}
          />
          <Button variant="primary" onClick={() => add.mutate()} disabled={!email.trim() || add.isPending}>
            <SwapLabel show={add.isPending ? 'Adding…' : 'Add'} options={['Add', 'Adding…']} />
          </Button>
        </div>
      )}
      {removing && (
        <Confirm tone="danger" title={removing.user_id === myID ? `Leave ${ws.name}?` : `Remove ${removing.name || removing.email}?`}
          confirm={removing.user_id === myID ? 'Leave' : 'Remove'} pending={removing.user_id === myID ? 'Leaving…' : 'Removing…'}
          action={async () => {
            await remove.mutateAsync(removing.user_id)
            // Leaving drops access to everything cached under this workspace.
            if (removing.user_id === myID) { setWorkspace(null); qc.clear(); window.location.assign('/') }
          }} onClose={() => setRemoving(null)}>
          <p className="text-sm text-body">{removing.user_id === myID
            ? 'You lose access to its instances, policies, secrets and keys until an owner adds you again.'
            : 'They lose access to this workspace until an owner adds them again.'}</p>
        </Confirm>
      )}
      {isOwner && (changesQ.data?.changes.length ?? 0) > 0 && (
        <section className="mt-8 max-w-2xl">
          <h3 className="mb-2 text-sm font-semibold text-ink">Recent changes</h3>
          <div className="max-h-64 divide-y divide-line overflow-y-auto rounded-[3px] border border-line text-xs text-sec">
            {changesQ.data!.changes.map((c) => (
              <div key={c.id} className="flex justify-between px-3 py-2">
                <span>{CHANGE_LABEL[c.change] ?? c.change}{c.role ? ` · ${c.role}` : ''}</span>
                <span className="tabular-nums text-mute">{new Date(c.created_at).toLocaleString()}</span>
              </div>
            ))}
          </div>
        </section>
      )}
    </div>
  )
}
