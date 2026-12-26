import { useState } from 'react'
import { useQueryClient } from '@tanstack/react-query'
import { api } from '../api'
import { RadioGroup, RadioItem } from '../ui/core'
import { CopyBlock, MCPGuide } from './MCP'
import { appDevMCPURL, appRuntimeMCPURL } from '../mcpSnippets'
import { Button, Field, Modal, SwapLabel, inputCls } from './ui'

// AppKeyModal creates an application-bound API key and shows the secret
// once. Invoke keys call the published release via the runtime MCP
// endpoint (/mcp/apps/{id}); develop keys edit and test the draft via
// the dev MCP endpoint (/mcp/dev/applications/{id}).
export function AppKeyModal({ appId, appName, workspaceId, onClose }: {
  appId: string
  appName: string
  workspaceId: string
  onClose: () => void
}) {
  const [access, setAccess] = useState<'invoke' | 'develop'>('invoke')
  const develop = access === 'develop'
  const [name, setName] = useState(`${appName} · invoke`)
  const [days, setDays] = useState(90)
  const qc = useQueryClient()
  const [secret, setSecret] = useState('')
  const [err, setErr] = useState('')
  const [busy, setBusy] = useState(false)
  const create = async () => {
    setErr(''); setBusy(true)
    try {
      const r = await api.post<{ secret: string }>(`/api/v1/keys?workspace=${workspaceId}`, {
        name, application_id: appId, expires_in_seconds: days * 86400, ...(develop ? { develop: true } : {}),
      })
      setSecret(r.secret)
      qc.invalidateQueries({ queryKey: ['keys'] })
    } catch (e: any) { setErr(e.message) } finally { setBusy(false) }
  }
  const endpoint = develop
    ? appDevMCPURL(window.location.origin, appId)
    : appRuntimeMCPURL(window.location.origin, appId)
  return (
    <Modal title="Create application key" onClose={onClose} dirty={secret ? true : undefined}
      bodyClassName="h-[min(52vh,340px)]"
      discardPrompt={secret ? "The key secret won't be shown again." : undefined} discardConfirm="Close" footer={
      secret ? <Button variant="primary" onClick={onClose}>Done</Button>
        : <><Button onClick={onClose}>Cancel</Button><Button variant="primary" onClick={create} disabled={!name.trim() || busy}><SwapLabel show={busy ? 'Creating…' : 'Create key'} options={['Create key', 'Creating…']} /></Button></>
    }>
      {!secret ? (
        <div className="space-y-3 text-sm">
          <Field label="Key name"><input className={inputCls} value={name} onChange={(e) => setName(e.target.value)} /></Field>
          <Field label="Expires in (days; 0 = never)"><input type="number" className={inputCls} value={days} onChange={(e) => setDays(Number(e.target.value))} /></Field>
          <Field label="Access">
            <RadioGroup value={access} onValueChange={(v) => {
              setAccess(v)
              setName((n) => n === `${appName} · invoke` || n === `${appName} · develop` ? `${appName} · ${v === 'develop' ? 'develop' : 'invoke'}` : n)
            }} ariaLabel="Application key access" className="grid gap-2 sm:grid-cols-2">
              {(['invoke', 'develop'] as const).map((a) => (
                <label key={a} htmlFor={`app-key-access-${a}`} className={`flex cursor-pointer items-start gap-2 rounded-[3px] border px-3 py-2 text-xs ${access === a ? 'border-accent bg-accent/5' : 'border-line'}`}>
                  <RadioItem id={`app-key-access-${a}`} value={a} className="mt-0.5" />
                  <span>
                    <span className="block font-medium text-ink">{a === 'invoke' ? 'Invoke only' : 'Agent development'}</span>
                    <span className="block text-mute">
                      {a === 'invoke'
                        ? 'call the published application via runtime MCP or REST; no draft access'
                        : 'edit, test and check this draft over dev MCP; publishing stays in the console'}
                    </span>
                  </span>
                </label>
              ))}
            </RadioGroup>
          </Field>
          <div className="rounded-[3px] border border-line px-3 py-2 text-xs">
            <span className="mb-1 block font-medium text-ink">
              {develop ? 'Dev MCP endpoint (authoring)' : 'Runtime MCP endpoint (published invoke)'}
            </span>
            <code className="block break-all font-mono text-sec">{endpoint}</code>
            <span className="mt-1 block text-mute">Client configuration appears here after the key is created.</span>
          </div>
          {err && <p className="text-xs text-warn-text">{err}</p>}
        </div>
      ) : (
        <div className="space-y-3 text-sm">
          <p className="text-sec">Shown once.</p>
          <CopyBlock text={secret} mono />
          <MCPGuide secret={secret} url={endpoint} />
        </div>
      )}
    </Modal>
  )
}
