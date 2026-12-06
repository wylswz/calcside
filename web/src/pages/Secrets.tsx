import { useState, type ReactNode } from 'react'
import { useMutation, useQuery, useQueryClient } from '@tanstack/react-query'
import { LockKeyhole } from 'lucide-react'
import { api, ApiError, Secret, wsPath } from '../api'
import { Button, Confirm, Field, Modal, ModalCancel, Notice, PageHeader, SwapLabel, Tag, inputCls } from '../components/ui'
import { EmptyState } from '../ui/core'
import { fmtTime } from '../format'
import { useRole } from '../workspace'

// Form feedback sits in the footer beside the buttons that cause it (P5);
// Cancel goes through the dialog's guarded close (C2).
function FormFooter({ err, children }: { err: string; children: ReactNode }) {
  return (
    <>
      <p role="status" aria-live="polite" title={err} className="min-w-0 flex-1 truncate text-xs text-warn-text">{err}</p>
      <div className="ml-auto flex gap-2">
        <ModalCancel />
        {children}
      </div>
    </>
  )
}

function SecretForm({ onClose }: { onClose: () => void }) {
  const qc = useQueryClient()
  const [name, setName] = useState('')
  const [value, setValue] = useState('')
  const [domains, setDomains] = useState('')
  const [err, setErr] = useState('')
  const create = useMutation({
    mutationFn: () =>
      api.post<{ secret: Secret }>(wsPath('/api/v1/secrets'), {
        name, value,
        allowed_domains: domains.split('\n').map((s) => s.trim()).filter(Boolean),
      }),
    onSuccess: () => { qc.invalidateQueries({ queryKey: ['secrets'] }); onClose() },
    onError: (e: Error) => setErr(e.message),
  })
  return (
    <Modal title="New secret" onClose={onClose} footer={
      <FormFooter err={err}>
        <Button variant="primary" disabled={!name || !value || create.isPending} onClick={() => create.mutate()}>
          <SwapLabel show={create.isPending ? 'Creating…' : 'Create'} options={['Create', 'Creating…']} />
        </Button>
      </FormFooter>
    }>
      <div className="space-y-4">
        <Field label="Name (SCREAMING_SNAKE)">
          <input className={inputCls + ' font-mono'} value={name} onChange={(e) => setName(e.target.value)} placeholder="GH_TOKEN" />
        </Field>
        <Field label="Value (write-only — never shown again)">
          <textarea className={inputCls + ' font-mono text-xs'} rows={2} value={value}
            onChange={(e) => setValue(e.target.value)} autoComplete="off" spellCheck={false} />
        </Field>
        <Field label="Allowed domains (optional; one per line; empty = any host allowed by net)">
          <textarea className={inputCls + ' font-mono text-xs'} rows={3} value={domains}
            onChange={(e) => setDomains(e.target.value)} placeholder="api.github.com" />
        </Field>
      </div>
    </Modal>
  )
}

function EditDomains({ s, onClose }: { s: Secret; onClose: () => void }) {
  const qc = useQueryClient()
  const [domains, setDomains] = useState(s.allowed_domains.join('\n'))
  const [rotate, setRotate] = useState('')
  const [err, setErr] = useState('')
  const save = useMutation({
    mutationFn: () =>
      api.put<{ secret: Secret }>(`/api/v1/secrets/${s.id}`, {
        ...(rotate ? { value: rotate } : {}),
        allowed_domains: domains.split('\n').map((x) => x.trim()).filter(Boolean),
      }),
    onSuccess: () => { qc.invalidateQueries({ queryKey: ['secrets'] }); onClose() },
    onError: (e: Error) => setErr(e.message),
  })
  return (
    <Modal title={`Edit ${s.name}`} onClose={onClose} footer={
      <FormFooter err={err}>
        <Button variant="primary" disabled={save.isPending} onClick={() => save.mutate()}>
          <SwapLabel show={save.isPending ? 'Saving…' : 'Save'} options={['Save', 'Saving…']} />
        </Button>
      </FormFooter>
    }>
      <div className="space-y-4">
        <Field label="Allowed domains (optional; one per line; empty = any host allowed by net)">
          <textarea className={inputCls + ' font-mono text-xs'} rows={3} value={domains} onChange={(e) => setDomains(e.target.value)} />
        </Field>
        <Field label="Rotate value (optional — write-only)">
          <input type="password" className={inputCls + ' font-mono'} value={rotate} onChange={(e) => setRotate(e.target.value)} placeholder="leave blank to keep current value" autoComplete="new-password" />
        </Field>
      </div>
    </Modal>
  )
}

export default function Secrets({ bare }: { bare?: boolean }) {
  const qc = useQueryClient()
  const role = useRole()
  const canEdit = role === 'owner' || role === 'editor'
  const [showNew, setShowNew] = useState(false)
  const [editing, setEditing] = useState<Secret | null>(null)
  const [deleting, setDeleting] = useState<Secret | null>(null)
  const { data, error } = useQuery({
    queryKey: ['secrets'],
    queryFn: () => api.get<{ secrets: Secret[] }>(wsPath('/api/v1/secrets')),
    retry: false,
  })
  const del = useMutation({
    mutationFn: (id: string) => api.del(`/api/v1/secrets/${id}`),
    onSuccess: () => qc.invalidateQueries({ queryKey: ['secrets'] }),
  })

  const disabled = error instanceof ApiError && error.code === 'secrets_disabled'
  // Viewers and a disabled vault never offer actions that cannot succeed.
  const newButton = canEdit && !disabled ? <Button variant="primary" onClick={() => setShowNew(true)}>New secret</Button> : undefined

  return (
    <div>
      {bare && <div className="ws-pane-bar"><span className="ws-pane-title">Secrets</span><span className="ws-pane-actions">{newButton}</span></div>}
      {!bare && <PageHeader title="Secrets" actions={newButton} />}
      {disabled && (
        <Notice tone="warning">
          Secrets vault is disabled on this server (no <code>--secret-key</code>). Inline per-instance secrets still work.
        </Notice>
      )}
      {!disabled && data && data.secrets.length === 0 && (
        <EmptyState icon={<LockKeyhole className="h-5 w-5" strokeWidth={1.5} />} title="No secrets"
          description="Vault secrets are write-only values that instances reference by name, optionally limited to allowed domains." action={newButton} />
      )}
      {!disabled && (data?.secrets.length ?? 0) > 0 && (
        <div className="tbl-wrap">
          <table className="tbl">
            <thead>
              <tr><th>Name</th><th>Allowed domains</th><th>Updated</th><th /></tr>
            </thead>
            <tbody>
              {data!.secrets.map((s) => (
                <tr key={s.id} className="row-hover">
                  <td className="font-mono text-xs font-medium text-ink">{s.name}</td>
                  <td>
                    <span className="flex flex-wrap gap-1">
                      {s.allowed_domains.length ? s.allowed_domains.map((d) => <Tag key={d}>{d}</Tag>) : <span className="text-xs text-mute">any</span>}
                    </span>
                  </td>
                  <td className="whitespace-nowrap text-xs text-sec">{fmtTime(s.updated_at)}</td>
                  <td className="space-x-2 whitespace-nowrap text-right">
                    {canEdit && <Button size="sm" onClick={() => setEditing(s)}>Edit</Button>}
                    {canEdit && <Button size="sm" variant="danger" onClick={() => setDeleting(s)}>Delete</Button>}
                  </td>
                </tr>
              ))}
            </tbody>
          </table>
        </div>
      )}
      {showNew && <SecretForm onClose={() => setShowNew(false)} />}
      {editing && <EditDomains s={editing} onClose={() => setEditing(null)} />}
      {deleting && (
        <Confirm tone="danger" title={`Delete secret ${deleting.name}?`} confirm="Delete" pending="Deleting…"
          action={() => del.mutateAsync(deleting.id)} onClose={() => setDeleting(null)}>
          <p className="text-sm text-body">This cannot be undone.</p>
        </Confirm>
      )}
    </div>
  )
}
