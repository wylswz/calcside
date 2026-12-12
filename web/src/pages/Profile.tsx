import { useState } from 'react'
import { useMutation } from '@tanstack/react-query'
import { api, AdminUserInspection, AdminWorkspaceInspection, User } from '../api'
import { Button, Confirm, Field, ListPage, Notice, SectionTitle, SwapLabel, inputCls } from '../components/ui'

export default function Profile({ user }: { user: User }) {
  const [currentPassword, setCurrentPassword] = useState('')
  const [newPassword, setNewPassword] = useState('')
  const [confirmation, setConfirmation] = useState('')
  const [validationError, setValidationError] = useState('')
  const changePassword = useMutation({
    mutationFn: () => api.post('/api/v1/me/password', { current_password: currentPassword, new_password: newPassword }),
    onSuccess: () => {
      setCurrentPassword('')
      setNewPassword('')
      setConfirmation('')
      window.location.replace('/login?password_changed=1')
    },
  })
  const error = validationError || changePassword.error?.message

  return (
    <ListPage title="Profile">
      <div className="max-w-xl p-4">
      <SectionTitle>Account</SectionTitle>
      <dl className="mb-10 grid grid-cols-[auto_1fr] gap-x-8 gap-y-3 text-sm">
        <dt className="text-sec">Name</dt><dd className="text-ink">{user.name || '—'}</dd>
        <dt className="text-sec">{user.username ? 'Login name' : 'Email'}</dt><dd className="break-all text-ink">{user.username || user.email}</dd>
        <dt className="text-sec">Role</dt><dd className="text-ink">{user.is_admin ? 'Administrator' : 'User'}</dd>
      </dl>
      <SectionTitle>Password</SectionTitle>
      {user.has_password ? (
        <form className="space-y-4" onSubmit={(e) => {
          e.preventDefault()
          changePassword.reset()
          setValidationError('')
          const bytes = new TextEncoder().encode(newPassword).length
          if (bytes < 8 || bytes > 72) {
            setValidationError('Password must contain 8–72 UTF-8 bytes.')
          } else if (newPassword !== confirmation) {
            setValidationError('New passwords do not match.')
          } else {
            changePassword.mutate()
          }
        }}>
          <p className="text-sm text-sec">Signs out all sessions.</p>
          <Field label="Current password">
            <input className={inputCls} type="password" name="current-password" autoComplete="current-password" required
              value={currentPassword} onChange={(e) => setCurrentPassword(e.target.value)} disabled={changePassword.isPending} />
          </Field>
          <Field label="New password">
            <input className={inputCls} type="password" name="new-password" autoComplete="new-password" required maxLength={72}
              value={newPassword} onChange={(e) => setNewPassword(e.target.value)} disabled={changePassword.isPending} />
          </Field>
          <Field label="Confirm new password">
            <input className={inputCls} type="password" name="confirm-password" autoComplete="new-password" required maxLength={72}
              value={confirmation} onChange={(e) => setConfirmation(e.target.value)} disabled={changePassword.isPending} />
          </Field>
          {error && <div role="alert"><Notice tone="warning">{error}</Notice></div>}
          <Button type="submit" variant="primary" disabled={changePassword.isPending}>
            <SwapLabel show={changePassword.isPending ? 'Changing password…' : 'Change password'} options={['Change password', 'Changing password…']} />
          </Button>
        </form>
      ) : (
        <Notice>This account does not use a local password.</Notice>
      )}
      {user.is_admin && <AdminTenantControls />}
      </div>
    </ListPage>
  )
}

function AdminTenantControls() {
  const [targetKind, setTargetKind] = useState<'user' | 'workspace'>('user')
  const [targetID, setTargetID] = useState('')
  const [reason, setReason] = useState('')
  const [terminateID, setTerminateID] = useState('')
  const [userDetail, setUserDetail] = useState<AdminUserInspection | null>(null)
  const [wsDetail, setWsDetail] = useState<AdminWorkspaceInspection | null>(null)
  const [confirmAction, setConfirmAction] = useState<null | {
    title: string
    body: string
    label: string
    pending: string
    run: () => Promise<void>
  }>(null)
  const [statusMsg, setStatusMsg] = useState('')

  const inspect = useMutation({
    mutationFn: async () => {
      const id = targetID.trim()
      if (!id) throw new Error('Enter a user or workspace ID.')
      if (targetKind === 'user') {
        const res = await api.get<AdminUserInspection>(`/api/v1/admin/users/${encodeURIComponent(id)}`)
        setWsDetail(null)
        setUserDetail(res)
      } else {
        const res = await api.get<AdminWorkspaceInspection>(`/api/v1/admin/workspaces/${encodeURIComponent(id)}`)
        setUserDetail(null)
        setWsDetail(res)
      }
      setStatusMsg('')
    },
  })

  const runAdmin = useMutation({
    mutationFn: async (fn: () => Promise<void>) => { await fn() },
  })

  const refreshInspected = async () => {
    if (!targetID.trim()) return
    await inspect.mutateAsync()
  }

  const adminErr = (inspect.error || runAdmin.error) as Error | null

  return (
    <section className="mt-10 border-t border-line pt-8">
      <SectionTitle>Admin tenant controls</SectionTitle>
      <p className="mb-4 text-sm text-sec">
        Inspect or suspend a user or workspace, revoke credentials, or terminate an instance.
      </p>
      {adminErr && <div className="mb-4" role="alert"><Notice tone="warning">{adminErr.message}</Notice></div>}
      {statusMsg && <div className="mb-4"><Notice>{statusMsg}</Notice></div>}

      <form className="mb-4 flex flex-wrap items-end gap-2" onSubmit={(e) => { e.preventDefault(); inspect.mutate() }}>
        <Field label="Target">
          <div className="flex gap-1">
            <Button type="button" size="sm" variant={targetKind === 'user' ? 'primary' : undefined}
              onClick={() => { setTargetKind('user'); setWsDetail(null) }}>User</Button>
            <Button type="button" size="sm" variant={targetKind === 'workspace' ? 'primary' : undefined}
              onClick={() => { setTargetKind('workspace'); setUserDetail(null) }}>Workspace</Button>
          </div>
        </Field>
        <div className="min-w-[14rem] flex-1">
          <Field label={targetKind === 'user' ? 'User ID' : 'Workspace ID'}>
            <input className={inputCls} placeholder={targetKind === 'user' ? 'usr_…' : 'ws_…'}
              value={targetID} onChange={(e) => setTargetID(e.target.value)} />
          </Field>
        </div>
        <Button type="submit" variant="primary" disabled={inspect.isPending || !targetID.trim()}>
          <SwapLabel show={inspect.isPending ? 'Loading…' : 'Inspect'} options={['Inspect', 'Loading…']} />
        </Button>
      </form>

      {userDetail && (
        <div className="mb-6 rounded-[3px] border border-line p-4 text-sm">
          <dl className="mb-4 grid grid-cols-[auto_1fr] gap-x-6 gap-y-2">
            <dt className="text-sec">User</dt><dd className="text-ink">{userDetail.id} · {userDetail.email}</dd>
            <dt className="text-sec">Status</dt><dd className="text-ink">{userDetail.suspended_at ? `Suspended (${userDetail.suspended_reason || 'no reason'})` : 'Active'}</dd>
            <dt className="text-sec">Live instances</dt><dd className="text-ink">{userDetail.live_instances}</dd>
            <dt className="text-sec">Workspaces</dt><dd className="text-ink">{userDetail.workspaces}</dd>
          </dl>
          <div className="mb-3">
            <Field label="Suspension reason">
              <input className={inputCls} placeholder="Policy violation or incident reference"
                value={reason} onChange={(e) => setReason(e.target.value)} />
            </Field>
          </div>
          <div className="flex flex-wrap gap-2">
            {userDetail.suspended_at ? (
              <Button size="sm" variant="primary" disabled={runAdmin.isPending} onClick={() => runAdmin.mutate(async () => {
                await api.post(`/api/v1/admin/users/${encodeURIComponent(userDetail.id)}/restore`)
                setStatusMsg(`Restored user ${userDetail.id}.`)
                await refreshInspected()
              })}>Restore user</Button>
            ) : (
              <Button size="sm" variant="danger" disabled={runAdmin.isPending} onClick={() => setConfirmAction({
                title: 'Suspend user?',
                body: `Suspend ${userDetail.email}, revoke all sessions and API keys, and terminate active instances?`,
                label: 'Suspend user',
                pending: 'Suspending…',
                run: async () => {
                  await api.post(`/api/v1/admin/users/${encodeURIComponent(userDetail.id)}/suspend`, { reason: reason.trim() })
                  setStatusMsg(`Suspended user ${userDetail.id}.`)
                  await refreshInspected()
                },
              })}>Suspend user</Button>
            )}
            <Button size="sm" variant="danger" disabled={runAdmin.isPending} onClick={() => setConfirmAction({
              title: 'Revoke credentials?',
              body: `Revoke all active sessions and API keys for ${userDetail.email}?`,
              label: 'Revoke credentials',
              pending: 'Revoking…',
              run: async () => {
                await api.post(`/api/v1/admin/users/${encodeURIComponent(userDetail.id)}/revoke-credentials`)
                setStatusMsg(`Revoked credentials for ${userDetail.id}.`)
              },
            })}>Revoke credentials</Button>
          </div>
        </div>
      )}

      {wsDetail && (
        <div className="mb-6 rounded-[3px] border border-line p-4 text-sm">
          <dl className="mb-4 grid grid-cols-[auto_1fr] gap-x-6 gap-y-2">
            <dt className="text-sec">Workspace</dt><dd className="text-ink">{wsDetail.id} · {wsDetail.name}</dd>
            <dt className="text-sec">Status</dt><dd className="text-ink">{wsDetail.suspended_at ? `Suspended (${wsDetail.suspended_reason || 'no reason'})` : 'Active'}</dd>
            <dt className="text-sec">Live instances</dt><dd className="text-ink">{wsDetail.live_instances}</dd>
            <dt className="text-sec">Members</dt><dd className="text-ink">{wsDetail.member_count}</dd>
          </dl>
          <div className="mb-3">
            <Field label="Suspension reason">
              <input className={inputCls} placeholder="Policy violation or incident reference"
                value={reason} onChange={(e) => setReason(e.target.value)} />
            </Field>
          </div>
          <div className="flex flex-wrap gap-2">
            {wsDetail.suspended_at ? (
              <Button size="sm" variant="primary" disabled={runAdmin.isPending} onClick={() => runAdmin.mutate(async () => {
                await api.post(`/api/v1/admin/workspaces/${encodeURIComponent(wsDetail.id)}/restore`)
                setStatusMsg(`Restored workspace ${wsDetail.id}.`)
                await refreshInspected()
              })}>Restore workspace</Button>
            ) : (
              <Button size="sm" variant="danger" disabled={runAdmin.isPending} onClick={() => setConfirmAction({
                title: 'Suspend workspace?',
                body: `Suspend workspace ${wsDetail.name}, disable persistent replicas, and terminate active instances?`,
                label: 'Suspend workspace',
                pending: 'Suspending…',
                run: async () => {
                  await api.post(`/api/v1/admin/workspaces/${encodeURIComponent(wsDetail.id)}/suspend`, { reason: reason.trim() })
                  setStatusMsg(`Suspended workspace ${wsDetail.id}.`)
                  await refreshInspected()
                },
              })}>Suspend workspace</Button>
            )}
          </div>
        </div>
      )}

      <form className="flex flex-wrap items-end gap-2" onSubmit={(e) => {
        e.preventDefault()
        const id = terminateID.trim()
        if (!id) return
        setConfirmAction({
          title: 'Terminate instance?',
          body: `Immediately terminate instance ${id} and revoke any bound keys?`,
          label: 'Terminate',
          pending: 'Terminating…',
          run: async () => {
            await api.post(`/api/v1/admin/instances/${encodeURIComponent(id)}/terminate`)
            setTerminateID('')
            setStatusMsg(`Terminated instance ${id}.`)
          },
        })
      }}>
        <div className="min-w-[14rem] flex-1">
          <Field label="Force-terminate instance">
            <input className={inputCls} placeholder="ins_…" value={terminateID} onChange={(e) => setTerminateID(e.target.value)} />
          </Field>
        </div>
        <Button type="submit" variant="danger" disabled={runAdmin.isPending || !terminateID.trim()}>Terminate</Button>
      </form>

      {confirmAction && (
        <Confirm
          title={confirmAction.title}
          confirm={confirmAction.label}
          pending={confirmAction.pending}
          tone="danger"
          onClose={() => setConfirmAction(null)}
          action={confirmAction.run}
        >
          {confirmAction.body}
        </Confirm>
      )}
    </section>
  )
}
