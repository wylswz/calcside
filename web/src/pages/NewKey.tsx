import { useCallback, useMemo, useRef, useState } from 'react'
import { useNavigate } from 'react-router-dom'
import { useMutation, useQuery, useQueryClient } from '@tanstack/react-query'
import { api, APIKey, CreateKeyRequest, currentWorkspace, workspaces } from '../api'
import { Button, Field, ListPage, Loading, Notice, SwapLabel, inputCls } from '../components/ui'
import { Checkbox, RadioGroup, RadioItem } from '../ui/core'
import { SpecForm, type SpecFormHandle } from '../components/SpecForm'
import { CopyBlock, MCPGuide } from '../components/MCP'
import { mcpURL } from '../mcpSnippets'
import { allowedSummary } from '../activity'
import type { DraftError, InstanceDraft, InstanceSpec } from '../instanceDraft'

type Access = 'restricted' | 'full' | 'view' | 'appdev'
type ACL = NonNullable<CreateKeyRequest['acl']>
type InstanceAction = 'view' | 'run' | 'create' | 'delete'
type ApplicationAction = 'view' | 'invoke' | 'create' | 'edit'

const accessCards: { value: Access; label: string; description: string }[] = [
  { value: 'restricted', label: 'Restricted instance', description: 'create and run instances from one fixed boundary' },
  { value: 'full', label: 'Full workspace', description: 'instances and applications, including create and edit' },
  { value: 'view', label: 'View only', description: 'read instances, applications, runs and files; cannot run code' },
  { value: 'appdev', label: 'App development', description: 'create and edit applications; no application selection' },
]

const presets: Record<Access, ACL> = {
  restricted: {
    instances: { view: true, run: true, create: true, delete: false },
    applications: { view: false, invoke: false, create: false, edit: false },
  },
  full: {
    instances: { view: true, run: true, create: true, delete: true },
    applications: { view: true, invoke: true, create: true, edit: true },
  },
  view: {
    instances: { view: true, run: false, create: false, delete: false },
    applications: { view: true, invoke: false, create: false, edit: false },
  },
  appdev: {
    instances: { view: false, run: false, create: false, delete: false },
    applications: { view: true, invoke: true, create: true, edit: true },
  },
}

function toolSummary(acl: ACL): string {
  const tools: string[] = []
  if (acl.instances?.view) tools.push('notebook', 'read_section', 'list_files', 'read_file')
  if (acl.instances?.run) tools.push('exec', 'run_sections', 'add_section')
  if (acl.instances?.create) tools.push('create_instance')
  if (acl.instances?.delete) tools.push('delete_instance')
  if (acl.applications?.view) tools.push('list_applications')
  if (acl.applications?.create) tools.push('create_application')
  return tools.join(', ') || 'extensions only'
}

function aclSummary(acl: ACL): string {
  const on = (v?: boolean) => (v ? 'on' : 'off')
  return `instances ${on(acl.instances?.view)}/${on(acl.instances?.run)}/${on(acl.instances?.create)}/${on(acl.instances?.delete)} · apps ${on(acl.applications?.view)}/${on(acl.applications?.invoke)}/${on(acl.applications?.create)}/${on(acl.applications?.edit)}`
}

// NewKey creates a workspace key. Workspace keys carry an ACL; resource
// keys are created from the instance or application detail page.
export default function NewKey() {
  const nav = useNavigate()
  const qc = useQueryClient()
  const form = useRef<SpecFormHandle>(null)
  const [access, setAccess] = useState<Access>('restricted')
  const [acl, setAcl] = useState<ACL>(presets.restricted)
  const [name, setName] = useState('')
  const [days, setDays] = useState(90)
  const [maxInstances, setMaxInstances] = useState(2)
  const [specSummary, setSpecSummary] = useState('nothing granted')
  const [specIssues, setSpecIssues] = useState<string[]>([])
  const [err, setErr] = useState('')
  const [created, setCreated] = useState<{ key: APIKey; secret: string } | null>(null)

  const wsq = useQuery({ queryKey: ['workspaces'], queryFn: workspaces })
  const dest = wsq.data?.find((w) => w.id === (currentWorkspace() ?? wsq.data?.find((x) => x.personal)?.id))

  const reviewCb = useCallback((_draft: InstanceDraft, errors?: DraftError[], built?: { spec?: InstanceSpec }) => {
    setSpecIssues((errors ?? []).map((e) => `${e.section}: ${e.message}`))
    setSpecSummary(allowedSummary(built?.spec))
  }, [])

  const create = useMutation({
    mutationFn: (body: CreateKeyRequest) => api.post<{ key: APIKey; secret: string }>(
      `/api/v1/keys?workspace=${encodeURIComponent(dest!.id)}`, body),
    onSuccess: (r) => {
      setCreated(r)
      setErr('')
      qc.invalidateQueries({ queryKey: ['keys'] })
    },
    onError: (e: Error) => setErr(e.message),
  })

  const chooseAccess = (a: Access) => {
    setAccess(a)
    setAcl(presets[a])
  }

  const toggle = (kind: 'instances' | 'applications', action: InstanceAction | ApplicationAction, value: boolean) => {
    setAcl((prev) => {
      const next: ACL = {
        instances: { ...prev.instances },
        applications: { ...prev.applications },
      }
      if (kind === 'instances') {
        const cur = next.instances as Record<string, boolean>
        cur[action] = value
        if (action !== 'view' && value) cur.view = true
        if (action === 'view' && !value) {
          cur.run = false; cur.create = false; cur.delete = false
        }
      } else {
        const cur = next.applications as Record<string, boolean>
        cur[action] = value
        if (action !== 'view' && value) cur.view = true
        if (action === 'view' && !value) {
          cur.invoke = false; cur.create = false; cur.edit = false
        }
      }
      return next
    })
  }

  const submit = () => {
    setErr('')
    const body: CreateKeyRequest = { name: name.trim(), expires_in_seconds: days * 86400, acl }
    if (access === 'restricted') {
      const { spec, err: e } = form.current?.buildSpec() ?? {}
      if (e) { setErr(e); return }
      body.spec = spec
      body.max_instances = maxInstances
    }
    create.mutate(body)
  }

  const previewEndpoint = mcpURL(window.location.origin)
  const endpoint = created ? mcpURL(window.location.origin) : ''
  const guideNote = useMemo(() => {
    if (!created) return ''
    const k = created.key
    if (k.acl) {
      const a = k.acl
      if (a.instances?.view && a.instances?.run && a.instances?.create && a.instances?.delete &&
        a.applications?.view && a.applications?.invoke && a.applications?.create && a.applications?.edit) {
        return 'Full workspace authority: this agent can create and use instances and applications, but cannot publish or manage workspace configuration.'
      }
      if (a.applications?.create && !a.instances?.run) return 'Workspace App development: this agent can create and edit applications. Use the application MCP path returned by create_application for draft work.'
      if (a.instances?.run) return 'This agent can create and use workspace instances within the ACL. It cannot publish or manage workspace configuration.'
      return 'Read-only workspace MCP: this agent can inspect notebooks, applications and files but cannot run code.'
    }
    if (k.view_only) return 'Read-only: this agent can inspect notebooks and files but cannot run code.'
    if (k.restricted) return 'This agent can create and use only this key’s instances, within the boundary below.'
    return 'Full workspace authority: this agent inherits everything this key can reach over the API.'
  }, [created])

  if (wsq.isLoading) return <Loading />
  if (wsq.isError) return <div className="page"><Notice tone="warning">Could not load workspaces — retry shortly.</Notice></div>
  if (!dest) return <div className="page"><Notice tone="warning">You need a workspace to create an API key.</Notice></div>

  const canCreate = !!name.trim() && !create.isPending && (access !== 'restricted' || maxInstances > 0)

  if (created) {
    return (
      <ListPage title="API key created">
        <div className="max-w-4xl space-y-4 p-4">
          <p className="text-sm text-sec">The secret is shown once. Copy it now.</p>
          <Notice tone="warning">
            <span className="font-medium text-ink">Copy this secret now — it will never be shown again.</span>
          </Notice>
          <CopyBlock text={created.secret} mono />
          <div className="settings-card p-4">
            <MCPGuide secret={created.secret} url={endpoint} note={guideNote} />
          </div>
          <div className="flex justify-end">
            <Button variant="primary" onClick={() => nav('/workspace/keys')}>Done</Button>
          </div>
        </div>
      </ListPage>
    )
  }

  return (
    <ListPage title="New workspace key" actions={<Button onClick={() => nav('/workspace/keys')}>Cancel</Button>}>
      <div className="max-w-6xl p-4">
      <p className="mb-5 max-w-3xl text-sm text-sec">Workspace keys carry an ACL and can create/access instances and applications. Resource keys are created from an instance or application page.</p>

      <div className="space-y-5">
        <section className="settings-card p-4">
          <div className="grid gap-3 sm:grid-cols-2">
            <Field label="Key name"><input className={inputCls} value={name} maxLength={128} onChange={(e) => setName(e.target.value)} placeholder="e.g. research agent" /></Field>
            <Field label="Expires in (days; 0 = never)"><input type="number" className={inputCls} value={days} onChange={(e) => setDays(Number(e.target.value))} /></Field>
          </div>
        </section>

        <section className="settings-card p-4">
          <Field label="Preset">
            <RadioGroup value={access} onValueChange={chooseAccess} ariaLabel="Access preset" className="grid gap-2 sm:grid-cols-2">
              {accessCards.map((a) => (
                <label key={a.value} htmlFor={`key-access-${a.value}`} className={`flex cursor-pointer items-start gap-2 rounded-[3px] border px-3 py-2 text-xs ${access === a.value ? 'border-accent bg-accent/5' : 'border-line'}`}>
                  <RadioItem id={`key-access-${a.value}`} value={a.value} className="mt-0.5" />
                  <span>
                    <span className="block font-medium text-ink">{a.label}</span>
                    <span className="block text-mute">{a.description}</span>
                  </span>
                </label>
              ))}
            </RadioGroup>
          </Field>
        </section>

        <section className="settings-card p-4 space-y-4">
          <h2 className="text-sm font-semibold text-ink">Advanced ACL</h2>
          <p className="text-xs text-sec">Presets fill these in. Overrides narrow or extend the preset; publish, rollback, application delete and workspace configuration stay session-only.</p>
          {(['instances', 'applications'] as const).map((kind) => (
            <div key={kind} className="space-y-2">
              <h3 className="text-xs font-medium uppercase tracking-wide text-mute">{kind}</h3>
              <div className="grid gap-2 sm:grid-cols-2">
                {(['view', 'run', 'create', 'delete'] as const).filter((a) => kind === 'instances' || a !== 'delete').map((action) => {
                  const current = kind === 'instances'
                    ? (acl.instances as Record<string, boolean>)[action]
                    : (acl.applications as Record<string, boolean>)[action]
                  return (
                    <label key={`${kind}-${action}`} className="flex items-center gap-2 text-sm text-body">
                      <Checkbox checked={!!current} onCheckedChange={(v) => toggle(kind, action as InstanceAction & ApplicationAction, v)} />
                      {action}
                    </label>
                  )
                })}
                {kind === 'applications' && (['invoke', 'edit'] as const).map((action) => {
                  const current = (acl.applications as Record<string, boolean>)[action]
                  return (
                    <label key={`applications-${action}`} className="flex items-center gap-2 text-sm text-body">
                      <Checkbox checked={!!current} onCheckedChange={(v) => toggle('applications', action, v)} />
                      {action}
                    </label>
                  )
                })}
              </div>
            </div>
          ))}
          <p className="text-xs text-sec">ACL: <span className="font-mono text-ink">{aclSummary(acl)}</span></p>
        </section>

        {access === 'restricted' && (
          <div className="space-y-4">
            <section className="settings-card p-4">
              <Field label="Max instances">
                <input type="number" min={1} className={inputCls + ' !w-32'} value={maxInstances} onChange={(e) => setMaxInstances(Number(e.target.value))} />
              </Field>
            </section>
            <div className="builder-work-panel">
              <SpecForm ref={form} keyMode hideBasics workspaceId={dest.id} onSpecChange={reviewCb}
                footer={
                  <div className="space-y-2">
                    <p className="text-xs text-sec">Boundary: <span className="text-ink">{specSummary}</span></p>
                    <p className="text-xs text-sec">MCP endpoint: <code className="font-mono text-ink">{previewEndpoint}</code></p>
                    {specIssues.length > 0 && <ul className="text-xs text-warn-text">{specIssues.map((e, i) => <li key={i}>{e}</li>)}</ul>}
                    {err && <p className="text-xs text-warn-text" role="alert">{err}</p>}
                    <Button variant="primary" className="w-full" disabled={!canCreate} onClick={submit}>
                      <SwapLabel show={create.isPending ? 'Creating…' : 'Create key'} options={['Create key', 'Creating…']} />
                    </Button>
                  </div>
                } />
            </div>
          </div>
        )}

        {access !== 'restricted' && (
          <div className="grid gap-5 lg:grid-cols-[minmax(0,1fr)_320px]">
            <div className="settings-card p-4 space-y-2">
              <h2 className="text-sm font-semibold text-ink">Connection</h2>
              <p className="text-sm text-sec">{access === 'appdev'
                ? 'App development uses /mcp. The agent can create an application, then use the returned /mcp/applications/{id} path for draft work.'
                : 'The workspace MCP endpoint follows this key’s ACL.'}</p>
              <p className="text-xs text-sec">MCP endpoint: <code className="break-all font-mono text-ink">{previewEndpoint}</code></p>
              <p className="text-xs text-sec">Tools: <span className="font-mono text-ink">{toolSummary(acl)}</span></p>
            </div>
            <aside className="settings-card p-4 space-y-3 self-start">
              <h2 className="text-sm font-semibold text-ink">Summary</h2>
              <p className="text-sm text-sec">{aclSummary(acl)}</p>
              {err && <p className="text-xs text-warn-text" role="alert">{err}</p>}
              <Button variant="primary" className="w-full" disabled={!canCreate} onClick={submit}>
                <SwapLabel show={create.isPending ? 'Creating…' : 'Create key'} options={['Create key', 'Creating…']} />
              </Button>
            </aside>
          </div>
        )}
      </div>
      </div>
    </ListPage>
  )
}
