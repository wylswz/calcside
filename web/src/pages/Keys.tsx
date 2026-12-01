import { Link } from 'react-router-dom'
import { useRef, useState } from 'react'
import { useMutation, useQuery, useQueryClient } from '@tanstack/react-query'
import { api, APIKey, Application, CreateKeyRequest, wsPath } from '../api'
import { Button, Confirm, EmptyRow, Field, Modal, Notice, PageHeader, inputCls } from '../components/ui'
import { RadioGroup, RadioItem, Select } from '../ui/core'
import { SpecForm, type SpecFormHandle } from '../components/SpecForm'
import { CopyBlock, MCPGuide } from '../components/MCP'
import { appMCPURL } from '../mcpSnippets'
import { fmtTime } from '../format'
import { allowedSummary } from '../activity'

type Access = 'restricted' | 'application' | 'full' | 'view'


// SecretBlock shows the one-time secret with a copy button.

export default function Keys({ bare }: { bare?: boolean }) {
  const qc = useQueryClient()
  const form = useRef<SpecFormHandle>(null)
  const [showNew, setShowNew] = useState(false)
  const [name, setName] = useState('')
  const [days, setDays] = useState(90)
  const [access, setAccess] = useState<Access>('restricted')
  const [applicationId, setApplicationId] = useState('')
  const [maxInstances, setMaxInstances] = useState(2)
  const [secret, setSecret] = useState('')
  const [secretRestricted, setSecretRestricted] = useState(false)
  const [secretAppId, setSecretAppId] = useState('')
  const [secretDevelop, setSecretDevelop] = useState(false)
  const [err, setErr] = useState('')
  const [revoking, setRevoking] = useState<APIKey | null>(null)
  const startNew = () => {
    setShowNew(true); setSecret(''); setName(''); setErr(''); setAccess('restricted')
    setApplicationId(''); setSecretAppId(''); setSecretDevelop(false)
  }

  const { data } = useQuery({
    queryKey: ['keys'],
    queryFn: () => api.get<{ keys: APIKey[] }>(wsPath('/api/v1/keys')),
  })
  const applications = useQuery({
    queryKey: ['applications'],
    queryFn: () => api.get<{ applications: Application[] }>(wsPath('/api/v1/applications')),
    enabled: showNew && access === 'application',
  })
  const create = useMutation({
    mutationFn: (body: CreateKeyRequest) => api.post<{ key: APIKey; secret: string }>(wsPath('/api/v1/keys'), body),
    onSuccess: (r) => {
      setSecret(r.secret)
      setSecretRestricted(!!r.key.restricted)
      setSecretAppId(r.key.application_id ?? '')
      setSecretDevelop(!!r.key.develop)
      qc.invalidateQueries({ queryKey: ['keys'] })
    },
    onError: (e: Error) => setErr(e.message),
  })
  const revoke = useMutation({
    mutationFn: (id: string) => api.del(`/api/v1/keys/${id}`),
    onSuccess: () => qc.invalidateQueries({ queryKey: ['keys'] }),
  })

  const submit = () => {
    setErr('')
    const body: CreateKeyRequest = { name, expires_in_seconds: days * 86400 }
    if (access === 'restricted') {
      const { spec, err: e } = form.current?.buildSpec() ?? {}
      if (e) { setErr(e); return }
      body.spec = spec
      body.max_instances = maxInstances
    }
    if (access === 'application') {
      if (!applicationId) { setErr('Choose an application for this key.'); return }
      body.application_id = applicationId
      body.develop = true
    }
    if (access === 'view') body.view_only = true
    create.mutate(body)
  }
  const applicationOptions = (applications.data?.applications ?? []).map((a) => ({ value: a.id, label: a.name }))

  return (
    <div>
      {bare && <div className="ws-pane-bar"><span className="ws-pane-title">API keys</span><span className="ws-pane-actions"><Button variant="primary" onClick={startNew}>New key</Button></span></div>}
{!bare && <PageHeader title="API keys"
        actions={<Button variant="primary" onClick={startNew}>New key</Button>} />}
      <div className="tbl-wrap">
        <table className="tbl">
          <thead>
            <tr><th>Name</th><th>Prefix</th><th>Access</th><th>Created</th><th>Expires</th><th>Status</th><th /></tr>
          </thead>
          <tbody>
            {(data?.keys ?? []).map((k) => (
              <tr key={k.id} className={`row-hover ${k.revoked_at ? 'text-mute' : ''}`}>
                <td className={k.revoked_at ? 'line-through' : 'font-medium text-ink'}>{k.name}</td>
                <td className="font-mono text-xs">{k.prefix}…</td>
                <td className="max-w-[320px]">
                  {k.application_id
                    ? <Link to={`/applications/${k.application_id}`} className="link font-mono text-xs">application · {k.application_id.slice(0, 12)}{k.develop ? ' · develop' : ''}</Link>
                    : k.instance_id
                    ? <Link to={`/instances/${k.instance_id}`} className="link font-mono text-xs">instance · {k.instance_id.slice(0, 12)}</Link>
                    : k.view_only
                    ? <span className="font-mono text-xs text-sec">view only</span>
                    : k.restricted
                      ? <span className="block truncate font-mono text-xs text-sec" title={allowedSummary(k.spec)}>restricted · {allowedSummary(k.spec)}</span>
                      : <span className="font-mono text-xs text-sec">full access</span>}
                </td>
                <td className="whitespace-nowrap text-xs text-sec">{fmtTime(k.created_at)}</td>
                <td className="whitespace-nowrap text-xs text-sec">{k.expires_at ? fmtTime(k.expires_at) : 'never'}</td>
                <td className="text-xs">{k.revoked_at ? <span className="text-mute">revoked</span> : <span className="text-sec">active</span>}</td>
                <td className="text-right">
                  {!k.revoked_at && <Button size="sm" variant="danger" onClick={() => setRevoking(k)}>Revoke</Button>}
                </td>
              </tr>
            ))}
            {data && data.keys.length === 0 && <EmptyRow cols={7}>no keys</EmptyRow>}
          </tbody>
        </table>
      </div>

      {showNew && (
        <Modal title="New API key" onClose={() => setShowNew(false)} wide bodyClassName="h-[min(54vh,320px)]"
          dirty={secret ? true : undefined} discardPrompt={secret ? "The key secret won't be shown again." : undefined} discardConfirm="Close"
          footer={secret
            ? <div className="ml-auto"><Button onClick={() => setShowNew(false)}>Done</Button></div>
            : <div className="ml-auto flex items-center gap-2">
                <Button onClick={() => setShowNew(false)}>Cancel</Button>
                <Button variant="primary" disabled={!name || create.isPending || (access === 'application' && !applicationId)} onClick={submit}>Create</Button>
              </div>}>
          {!secret ? (
            <div className="space-y-4">
              <div className="grid grid-cols-2 gap-3">
                <Field label="Name"><input className={inputCls} value={name} onChange={(e) => setName(e.target.value)} /></Field>
                <Field label="Expires in (days; 0 = never)"><input type="number" className={inputCls} value={days} onChange={(e) => setDays(Number(e.target.value))} /></Field>
              </div>
              <Field label="Access">
                <RadioGroup value={access} onValueChange={setAccess} ariaLabel="Access" className="grid gap-2 sm:grid-cols-2">
                  {(['restricted', 'application', 'full', 'view'] as const).map((a) => (
                    <label key={a} htmlFor={`key-access-${a}`} className={`flex cursor-pointer items-start gap-2 rounded-[3px] border px-3 py-2 text-xs ${access === a ? 'border-accent bg-accent/5' : 'border-line'}`}>
                      <RadioItem id={`key-access-${a}`} value={a} className="mt-0.5" />
                      <span>
                        <span className="block font-medium text-ink">
                          {a === 'restricted' ? 'Restricted' : a === 'application' ? 'Application development' : a === 'full' ? 'Full access' : 'View only'}
                        </span>
                        <span className="block text-mute">
                          {a === 'restricted'
                            ? 'creates and uses instances from the spec below — for agents'
                            : a === 'application'
                              ? 'edit, test and check one application draft over MCP; publishing stays in the console'
                              : a === 'full'
                                ? 'the key can create any instance and use every instance and vault secret reference'
                                : "can see this workspace's instances, runs and files; cannot run code"}
                        </span>
                      </span>
                    </label>
                  ))}
                </RadioGroup>
              </Field>
              {access === 'application' && (
                <Field label="Application">
                  {applications.isLoading && <p className="text-xs text-sec">Loading applications…</p>}
                  {applications.isError && <p className="text-xs text-warn-text">Could not load applications.</p>}
                  {applications.data && (applications.data.applications ?? []).length === 0 && (
                    <p className="text-xs text-sec">No applications yet. <Link to="/applications/new" className="link">Create one</Link> first.</p>
                  )}
                  {(applications.data?.applications ?? []).length > 0 && (
                    <Select id="key-application" ariaLabel="Application" value={applicationId} onChange={setApplicationId}
                      placeholder="Choose an application" options={applicationOptions} className="w-full" />
                  )}
                </Field>
              )}
              {access === 'restricted' && (
                <>
                  <Field label="Max instances">
                    <input type="number" min={1} className={inputCls + ' !w-32'} value={maxInstances} onChange={(e) => setMaxInstances(Number(e.target.value))} />
                  </Field>
                  <SpecForm ref={form} keyMode />
                </>
              )}
              {err && <p className="text-xs text-warn-text">{err}</p>}
            </div>
          ) : (
            <div className="space-y-4">
              <Notice tone="warning">
                <span className="font-medium text-ink">Copy this secret now — it will never be shown again.</span>
              </Notice>
              <CopyBlock text={secret} mono />
              {secretRestricted && <MCPGuide secret={secret} />}
              {secretDevelop && secretAppId && <MCPGuide secret={secret} url={appMCPURL(window.location.origin, secretAppId)} />}
            </div>
          )}
        </Modal>
      )}
      {revoking && (
        <Confirm tone="danger" title={`Revoke key ${revoking.name}?`} confirm="Revoke" pending="Revoking…"
          action={() => revoke.mutateAsync(revoking.id)} onClose={() => setRevoking(null)}>
          <p className="text-sm text-body">This cannot be undone.</p>
        </Confirm>
      )}
    </div>
  )
}
