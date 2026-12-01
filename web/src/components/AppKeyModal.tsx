import { useState } from 'react'
import { useQueryClient } from '@tanstack/react-query'
import { api } from '../api'
import { Checkbox } from '../ui/core'
import { CopyBlock, MCPGuide } from './MCP'
import { Button, Field, Modal, SwapLabel, inputCls } from './ui'

// AppKeyModal creates an application-bound API key and shows the secret
// once. Invoke keys view + invoke this application; develop keys also
// edit and test its draft through the application MCP endpoint.
export function appMCPURL(origin: string, appId: string): string {
  return `${origin.replace(/\/$/, '')}/mcp/applications/${appId}`
}

export function AppKeyModal({ appId, appName, workspaceId, onClose }: {
  appId: string
  appName: string
  workspaceId: string
  onClose: () => void
}) {
  const [develop, setDevelop] = useState(false)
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
  return (
    <Modal title="Create API key" onClose={onClose} dirty={secret ? true : undefined}
      discardPrompt={secret ? "The key secret won't be shown again." : undefined} discardConfirm="Close" footer={
      secret ? <Button variant="primary" onClick={onClose}>Done</Button>
        : <><Button onClick={onClose}>Cancel</Button><Button variant="primary" onClick={create} disabled={!name.trim() || busy}><SwapLabel show={busy ? 'Creating…' : 'Create key'} options={['Create key', 'Creating…']} /></Button></>
    }>
      {!secret ? (
        <div className="space-y-3 text-sm">
          <Field label="Key name"><input className={inputCls} value={name} onChange={(e) => setName(e.target.value)} /></Field>
          <Field label="Expires in (days; 0 = never)"><input type="number" className={inputCls} value={days} onChange={(e) => setDays(Number(e.target.value))} /></Field>
          <label className="flex items-start gap-2">
            <Checkbox checked={develop} onCheckedChange={(v) => {
              setDevelop(v)
              setName((n) => n === `${appName} · invoke` || n === `${appName} · develop` ? `${appName} · ${v ? 'develop' : 'invoke'}` : n)
            }} />
            <span>
              <span className="text-ink">Allow agent development</span>
              <span className="block text-xs text-sec">The key can also edit, test and check the draft over MCP. Publishing, rollback and deletion stay in the console.</span>
            </span>
          </label>
          {err && <p className="text-xs text-warn-text">{err}</p>}
        </div>
      ) : (
        <div className="space-y-3 text-sm">
          <p className="text-sec">Shown once.</p>
          <CopyBlock text={secret} mono />
          {develop && <MCPGuide secret={secret} url={appMCPURL(window.location.origin, appId)} />}
        </div>
      )}
    </Modal>
  )
}
