import { useState } from 'react'
import { useMutation, useQuery, useQueryClient } from '@tanstack/react-query'
import CodeMirror from '@uiw/react-codemirror'
import { api, Policy, wsPath } from '../api'
import { ShieldCheck } from 'lucide-react'
import { Button, Field, Confirm, Modal, ModalCancel, PageHeader, SwapLabel, inputCls, Tag } from '../components/ui'
import { EmptyState, Select } from '../ui/core'
import { useRole } from '../workspace'
import { fmtTime } from '../format'
import { cmTheme } from '../components/codemirror'
import { useRegoEditor } from '../components/editor'

const POLICY_DOC = `deny is a partial set of strings. Any non-empty set denies the call.

Example — deny fs reads under /work/secrets:

  package calcside.hooks

  deny contains msg if {
      input.phase == "before"
      input.capability == "fs"
      input.op in {"read", "write", "append"}
      startswith(input.args.path, "/work/secrets")
      msg := sprintf("path %q is forbidden", [input.args.path])
  }`

const nameRe = /^(?!builtin\.)[A-Za-z0-9][A-Za-z0-9_.-]{0,63}$/

function PolicyEditor({ policy, onClose }: { policy: Policy | null; onClose: () => void }) {
  const qc = useQueryClient()
  const [name, setName] = useState(policy?.name ?? '')
  const [rego, setRego] = useState(policy?.rego ?? 'package calcside.hooks\n\n')
  const [validation, setValidation] = useState<{ valid: boolean; error?: string } | null>(null)
  const [err, setErr] = useState('')
  const [validating, setValidating] = useState(false)
  const [capability, setCapability] = useState('')
  const [op, setOp] = useState('')
  const editor = useRegoEditor(capability, op)
  const operations = editor.metadata?.capabilities.find((c) => c.name === capability)?.ops ?? []

  const save = useMutation({
    mutationFn: async () => {
      setErr('')
      if (policy) {
        return api.put<{ policy: Policy }>(`/api/v1/policies/${policy.id}`, { name, rego })
      }
      return api.post<{ policy: Policy }>(wsPath('/api/v1/policies'), { name, rego })
    },
    onSuccess: () => {
      qc.invalidateQueries({ queryKey: ['policies'] })
      onClose()
    },
    onError: (e: any) => setErr(e.message),
  })

  const validate = async () => {
    setErr('')
    setValidating(true)
    try {
      setValidation(await api.post<{ valid: boolean; error?: string }>('/api/v1/policies/validate', { rego }))
    } catch (e: any) {
      setErr(e.message)
    } finally {
      setValidating(false)
    }
  }

  // Feedback lives in the footer beside the buttons that cause it (P5);
  // the details stay in the content above.
  const nameInvalid = name !== '' && !nameRe.test(name)
  const feedback = err ? `Save failed: ${err}`
    : !name ? 'Enter a name to save.'
      : nameInvalid ? 'Name allows letters, digits, _ . - (max 64), not builtin.'
        : validation ? validation.valid ? 'Policy is valid.' : `Invalid Rego: ${validation.error}`
          : ''

  return (
    <Modal title={policy ? `Edit ${policy.name}` : 'New policy'} onClose={onClose} wide footer={
      <>
        <Button onClick={validate} disabled={validating}>
          <SwapLabel show={validating ? 'Validating…' : 'Validate'} options={['Validate', 'Validating…']} />
        </Button>
        <p role="status" aria-live="polite" title={feedback}
          className={`min-w-0 flex-1 truncate text-xs ${err || nameInvalid || (validation && !validation.valid) ? 'text-warn-text' : 'text-sec'}`}>
          {feedback}
        </p>
        <div className="ml-auto flex gap-2">
          <ModalCancel />
          <Button variant="primary" disabled={!nameRe.test(name) || save.isPending} onClick={() => save.mutate()}>
            <SwapLabel show={save.isPending ? 'Saving…' : 'Save'} options={['Save', 'Saving…']} />
          </Button>
        </div>
      </>
    }>
      <div className="grid gap-6 lg:grid-cols-[minmax(0,1.2fr)_minmax(0,1fr)]">
        <div className="min-w-0 space-y-4">
          <Field label="Name (referenced by spec.policies)">
            <input className={inputCls + ' font-mono'} value={name} onChange={(e) => setName(e.target.value)} placeholder="deny_net_hosts" />
          </Field>
          {name && !nameRe.test(name) && <p className="text-xs text-warn-text">letters, digits, _ . - (max 64), starting with a letter or digit; builtin. is reserved</p>}
          <div className="overflow-hidden rounded-md border border-line">
            <div className="flex items-center gap-3 border-b border-line px-3 py-2">
              <span className="text-xs font-medium text-sec">Rego</span>
              {validation && (
                <span className={`ml-auto truncate text-xs ${validation.valid ? 'text-ink' : 'text-warn-text'}`}>
                  {validation.valid ? '● valid' : validation.error}
                </span>
              )}
            </div>
            <CodeMirror value={rego} height="340px" extensions={editor.extensions} onChange={(v) => { setRego(v); setValidation(null) }} theme={cmTheme} />
            <div className="border-t border-line px-3 py-1.5 text-[11px] text-mute">
              Ctrl+Space to complete{editor.isFetching ? ' · Loading metadata…' : ''}
              {editor.error && <span className="ml-3 text-warn-text">Completion metadata unavailable</span>}
            </div>
          </div>
          {err && <p className="text-xs text-warn-text">{err}</p>}
        </div>
        <div className="min-w-0">
          <div className="mb-2 text-xs font-medium text-sec">Completion context</div>
          <div className="mb-2 grid grid-cols-2 gap-2">
            <Field label="Capability">
              <Select
                ariaLabel="Capability"
                className="w-full"
                value={capability}
                onChange={(v) => { setCapability(v); setOp('') }}
                options={[
                  { value: '', label: 'Select capability' },
                  ...(editor.metadata?.capabilities ?? [])
                    .filter((c): c is typeof c & { name: string } => !!c.name)
                    .map((c) => ({ value: c.name, label: c.name })),
                ]}
              />
            </Field>
            <Field label="Operation">
              <Select
                ariaLabel="Operation"
                className="w-full"
                value={op}
                onChange={setOp}
                disabled={!operations.length}
                options={[
                  { value: '', label: 'Select operation' },
                  ...operations
                    .filter((o): o is typeof o & { name: string } => !!o.name)
                    .map((o) => ({ value: o.name, label: o.name })),
                ]}
              />
            </Field>
          </div>
          <div className="mb-2 text-xs font-medium text-sec">Input schema</div>
          <pre className="pre mb-4 max-h-64 text-sec">{editor.fields.length ? editor.fields.map((s) => `${s.name}  ${s.detail ?? ''}`).join('\n') : editor.error ? 'Schema unavailable' : 'Loading schema…'}</pre>
          <pre className="pre max-h-64 text-sec">{POLICY_DOC}</pre>
        </div>
      </div>
    </Modal>
  )
}

export default function Policies({ bare }: { bare?: boolean }) {
  const qc = useQueryClient()
  const role = useRole()
  const canEdit = role === 'owner' || role === 'editor'
  const [editing, setEditing] = useState<Policy | null>(null)
  const [showNew, setShowNew] = useState(false)
  const [deleting, setDeleting] = useState<Policy | null>(null)
  const { data } = useQuery({
    queryKey: ['policies'],
    queryFn: () => api.get<{ policies: Policy[] }>(wsPath('/api/v1/policies')),
  })
  const del = useMutation({
    mutationFn: (id: string) => api.del(`/api/v1/policies/${id}`),
    onSuccess: () => qc.invalidateQueries({ queryKey: ['policies'] }),
  })

  // Viewers read the catalog but never see actions they cannot take.
  const newButton = canEdit ? <Button variant="primary" onClick={() => setShowNew(true)}>New policy</Button> : undefined

  return (
    <div>
      {bare && <div className="ws-pane-bar"><span className="ws-pane-title">Policies</span><span className="ws-pane-actions">{newButton}</span></div>}
      {!bare && <PageHeader title="Policies" actions={newButton} />}
      {data && data.policies.length === 0 && (
        <EmptyState icon={<ShieldCheck className="h-5 w-5" strokeWidth={1.5} />} title="No policies"
          description="Rego policies deny capability calls; instances and applications select them by name." action={newButton} />
      )}
      {(data?.policies.length ?? 0) > 0 && <div className="tbl-wrap">
        <table className="tbl">
          <thead>
            <tr><th>Name</th><th>Type</th><th>Updated</th><th /></tr>
          </thead>
          <tbody>
            {(data?.policies ?? []).map((p) => (
              <tr key={p.id} className="row-hover">
                <td>
                  <span className="font-mono font-medium text-ink">{p.name}</span>
                  {p.default && <span className="ml-2"><Tag>Default</Tag></span>}
                  {p.description && <p className="mt-1 max-w-xl text-xs text-mute">{p.description}</p>}
                </td>
                <td><Tag>{p.kind === 'builtin' ? 'Built-in' : 'Rego'}</Tag></td>
                <td className="whitespace-nowrap text-xs text-sec">{p.updated_at ? fmtTime(p.updated_at) : '—'}</td>
                <td className="space-x-2 whitespace-nowrap text-right">
                  {p.kind === 'builtin' || !canEdit ? <span className="text-xs text-mute">Read-only</span> : <>
                    <Button size="sm" onClick={() => setEditing(p)}>Edit</Button>
                    <Button size="sm" variant="danger" onClick={() => setDeleting(p)}>Delete</Button>
                  </>}
                </td>
              </tr>
            ))}
          </tbody>
        </table>
      </div>}
      {(editing || showNew) && <PolicyEditor policy={editing} onClose={() => { setEditing(null); setShowNew(false) }} />}
      {deleting && (
        <Confirm tone="danger" title={`Delete policy ${deleting.name}?`} confirm="Delete" pending="Deleting…"
          action={() => del.mutateAsync(deleting.id)} onClose={() => setDeleting(null)}>
          <p className="text-sm text-body">This cannot be undone.</p>
        </Confirm>
      )}
    </div>
  )
}
