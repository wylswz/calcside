import { useState } from 'react'
import { useQuery, useMutation, useQueryClient } from '@tanstack/react-query'
import { api, setWorkspace, Workspace, WorkspaceInvitation } from '../api'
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
  const [inviteNotice, setInviteNotice] = useState('')
  const [removing, setRemoving] = useState<Member | null>(null)
  const [revoking, setRevoking] = useState<WorkspaceInvitation | null>(null)
  const isOwner = ws.role === 'owner'
  const meQ = useQuery({ queryKey: ['me'], queryFn: () => api.get<{ user: { id: string } }>('/api/v1/me') })
  const myID = meQ.data?.user.id
  const membersQ = useQuery({
    queryKey: ['members', ws.id], enabled: !ws.personal,
    queryFn: () => api.get<{ members: Member[] }>(`/api/v1/workspaces/${ws.id}/members`),
  })
  const invitationsQ = useQuery({
    queryKey: ['invitations', ws.id], enabled: isOwner && !ws.personal,
    queryFn: () => api.get<{ invitations: WorkspaceInvitation[] }>(`/api/v1/workspaces/${ws.id}/invitations`),
  })
  const myInvitationsQ = useQuery({
    queryKey: ['my-invitations'],
    queryFn: () => api.get<{ invitations: WorkspaceInvitation[] }>('/api/v1/invitations'),
  })
  const changesQ = useQuery({
    queryKey: ['changes', ws.id], enabled: isOwner && !ws.personal,
    queryFn: () => api.get<{ changes: Change[] }>(`/api/v1/workspaces/${ws.id}/changes`),
  })
  const bump = () => Promise.all([
    qc.invalidateQueries({ queryKey: ['members', ws.id] }),
    qc.invalidateQueries({ queryKey: ['invitations', ws.id] }),
    qc.invalidateQueries({ queryKey: ['my-invitations'] }),
    qc.invalidateQueries({ queryKey: ['workspaces'] }),
    qc.invalidateQueries({ queryKey: ['changes', ws.id] }),
  ])
  const invite = useMutation({
    mutationFn: () => api.post(`/api/v1/workspaces/${ws.id}/invitations`, { email, role }),
    onSuccess: () => {
      setEmail('')
      setInviteNotice('Invitation sent. Access activates once accepted.')
      return bump()
    },
  })
  const revokeInvite = useMutation({
    mutationFn: (invID: string) => api.del(`/api/v1/workspaces/${ws.id}/invitations/${invID}`),
    onSuccess: bump,
  })
  const respondInvite = useMutation({
    mutationFn: (p: { id: string; accept: boolean }) => api.post(`/api/v1/invitations/${p.id}/${p.accept ? 'accept' : 'decline'}`),
    onSuccess: bump,
  })
  const setRoleM = useMutation({ mutationFn: (p: { uid: string; role: string }) => api.put(`/api/v1/workspaces/${ws.id}/members/${p.uid}`, { role: p.role }), onSuccess: bump })
  const remove = useMutation({ mutationFn: (uid: string) => api.del(`/api/v1/workspaces/${ws.id}/members/${uid}`), onSuccess: bump })

  const bar = <div className="ws-pane-bar"><span className="ws-pane-title">Members</span></div>
  const myInvitations = myInvitationsQ.data?.invitations ?? []
  const myInvitesSection = myInvitations.length > 0 && (
    <section className="mb-6 max-w-2xl">
      <h3 className="mb-2 text-sm font-semibold text-ink">Pending invitations for you</h3>
      <div className="divide-y divide-line rounded-[3px] border border-line text-sm">
        {myInvitations.map((inv) => (
          <div key={inv.id} className="flex items-center justify-between gap-3 px-3 py-2">
            <span className="text-ink">
              {inv.kind === 'share' ? `Instance share (${inv.instance_id})` : `Workspace ${inv.workspace_id}`}
              <span className="text-sec"> · {roleLabel(inv.role)}</span>
            </span>
            <div className="flex items-center gap-2">
              <Button size="sm" variant="primary" disabled={respondInvite.isPending} onClick={() => respondInvite.mutate({ id: inv.id, accept: true })}>Accept</Button>
              <Button size="sm" disabled={respondInvite.isPending} onClick={() => respondInvite.mutate({ id: inv.id, accept: false })}>Decline</Button>
            </div>
          </div>
        ))}
      </div>
    </section>
  )
  if (ws.personal) return <div>{bar}{myInvitesSection}<Notice>Personal workspaces have one member.</Notice></div>
  const err = (invite.error || setRoleM.error || respondInvite.error) as Error | null
  const members = membersQ.data?.members ?? []
  const pendingInvitations = invitationsQ.data?.invitations ?? []

  return (
    <div>
      {bar}
      {myInvitesSection}
      {err && <Notice tone="warning">{err.message}</Notice>}
      {inviteNotice && <Notice>{inviteNotice}</Notice>}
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
          <input className={inputCls + ' min-w-0 flex-1'} aria-label="Invite email" placeholder="Invite by email" value={email} onChange={(e) => { setEmail(e.target.value); setInviteNotice('') }} />
          <Select
            ariaLabel="Role"
            className="w-28 shrink-0"
            value={role}
            onChange={setRole}
            options={ROLE_OPTIONS}
          />
          <Button variant="primary" onClick={() => invite.mutate()} disabled={!email.trim() || invite.isPending}>
            <SwapLabel show={invite.isPending ? 'Inviting…' : 'Invite'} options={['Invite', 'Inviting…']} />
          </Button>
        </div>
      )}
      {isOwner && pendingInvitations.length > 0 && (
        <section className="mt-6 max-w-2xl">
          <h3 className="mb-2 text-sm font-semibold text-ink">Pending invitations</h3>
          <div className="divide-y divide-line rounded-[3px] border border-line text-sm">
            {pendingInvitations.map((inv) => (
              <div key={inv.id} className="flex items-center justify-between px-3 py-2">
                <span className="text-ink">{inv.email}<span className="text-sec"> · {roleLabel(inv.role)}</span></span>
                <Button size="sm" variant="danger" onClick={() => setRevoking(inv)}>Revoke…</Button>
              </div>
            ))}
          </div>
        </section>
      )}
      {revoking && (
        <Confirm tone="danger" title={`Revoke invitation for ${revoking.email}?`} confirm="Revoke" pending="Revoking…"
          action={() => revokeInvite.mutateAsync(revoking.id)} onClose={() => setRevoking(null)}>
          <p className="text-sm text-body">This pending invitation will no longer be accepted.</p>
        </Confirm>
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
            ? 'You lose access to its instances, policies, secrets and keys until an owner invites you again.'
            : 'They lose access to this workspace until an owner invites them again.'}</p>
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
