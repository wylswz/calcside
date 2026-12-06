import { useState } from 'react'
import { useMutation, useQueryClient } from '@tanstack/react-query'
import { api, setWorkspace, Workspace } from '../api'
import { Button, Confirm, Field, Notice, SwapLabel, inputCls } from '../components/ui'

// General workspace settings: rename (owners) and delete (owners, shared
// workspaces only — the server refuses deleting a personal workspace).
export default function WorkspaceGeneral({ ws }: { ws: Workspace }) {
  const qc = useQueryClient()
  const isOwner = ws.role === 'owner'
  const [name, setName] = useState(ws.name)
  const [confirmDel, setConfirmDel] = useState(false)
  const rename = useMutation({
    mutationFn: () => api.patch(`/api/v1/workspaces/${ws.id}`, { name: name.trim() }),
    onSuccess: () => Promise.all([
      qc.invalidateQueries({ queryKey: ['workspaces'] }),
      qc.invalidateQueries({ queryKey: ['changes', ws.id] }),
    ]),
  })
  const unchanged = name.trim() === '' || name.trim() === ws.name

  return (
    <div>
      <div className="ws-pane-bar"><span className="ws-pane-title">General</span></div>
      <div className="max-w-lg space-y-8">
        <section className="space-y-2">
          {isOwner ? (
            <>
              <Field label="Workspace name">
                <div className="flex gap-2">
                  <input className={inputCls + ' min-w-0 flex-1'} value={name} onChange={(e) => { setName(e.target.value); rename.reset() }}
                    onKeyDown={(e) => { if (e.key === 'Enter' && !unchanged && !rename.isPending) rename.mutate() }} />
                  <Button variant="primary" disabled={unchanged || rename.isPending} onClick={() => rename.mutate()}>
                    <SwapLabel show={rename.isPending ? 'Renaming…' : 'Rename'} options={['Rename', 'Renaming…']} />
                  </Button>
                </div>
              </Field>
              {/* feedback below the control it belongs to, never above it (P5) */}
              <p role="status" aria-live="polite" className={`min-h-4 text-xs ${rename.isError ? 'text-warn-text' : 'text-sec'}`}>
                {rename.isError ? (rename.error as Error).message : rename.isSuccess ? 'Renamed.' : ''}
              </p>
            </>
          ) : (
            <div>
              <span className="mb-1.5 block text-xs font-medium text-sec">Workspace name</span>
              <p className="text-sm text-ink">{ws.name}</p>
            </div>
          )}
          <p className="text-xs text-sec">Your role: {ws.role}{ws.personal ? ' · personal workspace' : ''}</p>
        </section>

        {isOwner && !ws.personal && (
          <section className="space-y-2">
            <h3 className="text-sm font-semibold text-ink">Delete workspace</h3>
            <p className="text-xs text-sec">Removes its members, policies and secrets and revokes its keys. A workspace with running instances cannot be deleted.</p>
            <Button variant="danger" onClick={() => setConfirmDel(true)}>Delete workspace…</Button>
          </section>
        )}
        {!isOwner && !ws.personal && <Notice>Only owners can rename or delete this workspace.</Notice>}
      </div>
      {confirmDel && (
        <Confirm tone="danger" title={`Delete ${ws.name}?`} confirm="Delete workspace" pending="Deleting…"
          action={async () => {
            await api.del(`/api/v1/workspaces/${ws.id}`)
            // Everything cached is scoped to the deleted workspace: fall
            // back to the personal one with a clean slate.
            setWorkspace(null)
            qc.clear()
            window.location.assign('/')
          }}
          onClose={() => setConfirmDel(false)}>
          <p className="text-sm text-body">Its policies, secrets and keys are deleted; this cannot be undone.</p>
        </Confirm>
      )}
    </div>
  )
}
