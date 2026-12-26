import { useState } from 'react'
import { useMutation, useQuery, useQueryClient } from '@tanstack/react-query'
import { Plug } from 'lucide-react'
import { api, ExtensionInfo, wsPath } from '../api'
import { findExtension, groupExtensions } from '../builderCatalog.ts'
import { Button, Confirm, Field, Modal, ModalCancel, Notice, PageHeader, SwapLabel, Tag, inputCls } from '../components/ui'
import { EmptyState, Select } from '../ui/core'
import { fmtTime } from '../format'
import { useRole } from '../workspace'

export interface ExtensionConnection {
  id: string
  user_id: string
  name: string
  extension_family: string
  source: string
  sum?: string
  auth_type: 'static' | 'oauth2'
  config: Record<string, unknown>
  secret_fields: string[]
  allowed_domains: string[]
  created_at: string
  updated_at: string
}

const NAME_RE = /^[A-Za-z0-9][A-Za-z0-9_.-]{0,63}$/

function nonSecretDefaults(entry?: ExtensionInfo): Record<string, unknown> {
  const out: Record<string, unknown> = {}
  for (const f of entry?.config ?? []) {
    if (f.type !== 'secret' && f.default !== undefined && f.default !== null) {
      out[f.name] = f.default
    }
  }
  return out
}

function ConnectionForm({ conn, entries, onClose }: {
  conn: ExtensionConnection | null
  entries: ExtensionInfo[]
  onClose: () => void
}) {
  const qc = useQueryClient()
  const initialSource = conn?.source ?? groupExtensions(entries)[0]?.latest.source ?? ''
  const initialEntry = findExtension(entries, initialSource)
  const [name, setName] = useState(conn?.name ?? '')
  const [source, setSource] = useState(initialSource)
  const [authType, setAuthType] = useState<'static' | 'oauth2'>(conn?.auth_type ?? 'static')
  const [config, setConfig] = useState<Record<string, unknown>>(() => conn ? { ...(conn.config ?? {}) } : nonSecretDefaults(initialEntry))
  const [secrets, setSecrets] = useState<Record<string, string>>({})
  const [domains, setDomains] = useState((conn?.allowed_domains ?? []).join(', '))
  const [err, setErr] = useState('')
  const entry = findExtension(entries, source)
  const redirectURL = `${window.location.origin}/api/v1/oauth/connections/callback`

  const save = useMutation({
    mutationFn: () => {
      const domList = domains.split(/[,\n]/).map((s) => s.trim()).filter(Boolean)
      const secretPayload: Record<string, string> = {}
      for (const [k, v] of Object.entries(secrets)) {
        if (v !== '') secretPayload[k] = v
      }
      const body = {
        name,
        source,
        sum: entry?.sum,
        auth_type: authType,
        config,
        ...(Object.keys(secretPayload).length > 0 ? { secrets: secretPayload } : {}),
        ...(domList.length > 0 ? { allowed_domains: domList } : {}),
      }
      return conn
        ? api.put<{ connection: ExtensionConnection }>(`/api/v1/connections/${conn.id}`, body)
        : api.post<{ connection: ExtensionConnection }>(wsPath('/api/v1/connections'), body)
    },
    onSuccess: () => { qc.invalidateQueries({ queryKey: ['connections'] }); onClose() },
    onError: (e: Error) => setErr(e.message),
  })

  const pickSource = (next: string) => {
    const e = findExtension(entries, next)
    setSource(next)
    setConfig(nonSecretDefaults(e))
    setSecrets({})
  }

  const valid = NAME_RE.test(name) && !!entry

  return (
    <Modal title={conn ? `Edit ${conn.name}` : 'New extension connection'} onClose={onClose} wide footer={
      <>
        <p role="status" aria-live="polite" className={`min-w-0 flex-1 truncate text-xs ${err || !valid ? 'text-warn-text' : 'text-sec'}`}>
          {err ? `Save failed: ${err}` : !NAME_RE.test(name) ? 'Enter a name (letters, digits, _ . -).' : !entry ? 'Choose an extension.' : ''}
        </p>
        <div className="ml-auto flex gap-2">
          <ModalCancel />
          <Button variant="primary" disabled={!valid || save.isPending} onClick={() => save.mutate()}>
            <SwapLabel show={save.isPending ? 'Saving…' : 'Save'} options={['Save', 'Saving…']} />
          </Button>
        </div>
      </>
    }>
      <div className="space-y-4">
        {!entries.length && <Notice tone="warning">No extensions are admitted on this server yet.</Notice>}
        <div className="grid gap-4 sm:grid-cols-2">
          <Field label="Connection name">
            <input className={inputCls + ' font-mono'} value={name} onChange={(e) => setName(e.target.value)} placeholder="github-prod" />
          </Field>
          <Field label="Extension">
            <Select
              ariaLabel="Extension"
              className="w-full"
              value={source}
              onChange={pickSource}
              options={[{ value: '', label: 'Choose an extension' }]}
              groups={groupExtensions(entries).map((f) => ({
                label: f.name,
                options: f.versions.map((v) => ({
                  value: v.source,
                  label: `${v.source}${v === f.latest ? ' (latest)' : ''}`,
                })),
              }))}
            />
          </Field>
        </div>

        {!conn && (
          <Field label="Authentication mode">
            <Select
              ariaLabel="Authentication mode"
              className="w-full"
              value={authType}
              onChange={(v) => setAuthType(v === 'oauth2' ? 'oauth2' : 'static')}
              options={[
                { value: 'static', label: 'Static secret / API token' },
                { value: 'oauth2', label: 'OAuth 2.0 (Authorization Code + PKCE)' },
              ]}
            />
          </Field>
        )}

        {authType === 'oauth2' && (
          <div className="space-y-3 rounded-[4px] border border-line p-3">
            <div className="text-xs">
              <span className="mb-1 block font-medium text-ink">Redirect URL (configure this on your OAuth provider)</span>
              <code className="block break-all rounded-[3px] border border-line bg-bg px-2 py-1.5 font-mono text-sec">{redirectURL}</code>
            </div>
            <div className="grid gap-3 sm:grid-cols-2">
              <Field label="OAuth Client ID">
                <input className={inputCls + ' font-mono text-xs'} value={secrets.oauth_client_id ?? ''} onChange={(e) => setSecrets((s) => ({ ...s, oauth_client_id: e.target.value }))} placeholder={conn ? 'Leave blank to keep existing' : 'client_id'} />
              </Field>
              <Field label="OAuth Client Secret">
                <input type="password" autoComplete="new-password" className={inputCls + ' font-mono text-xs'} value={secrets.oauth_client_secret ?? ''} onChange={(e) => setSecrets((s) => ({ ...s, oauth_client_secret: e.target.value }))} placeholder={conn ? 'Leave blank to keep existing' : 'client_secret'} />
              </Field>
            </div>
            <div className="grid gap-3 sm:grid-cols-2">
              <Field label="Authorization URL (optional; uses extension default)">
                <input className={inputCls + ' font-mono text-xs'} value={String(config.oauth_authorization_url ?? '')} onChange={(e) => setConfig((c) => ({ ...c, oauth_authorization_url: e.target.value }))} placeholder="https://github.com/login/oauth/authorize" />
              </Field>
              <Field label="Token URL (optional; uses extension default)">
                <input className={inputCls + ' font-mono text-xs'} value={String(config.oauth_token_url ?? '')} onChange={(e) => setConfig((c) => ({ ...c, oauth_token_url: e.target.value }))} placeholder="https://github.com/login/oauth/access_token" />
              </Field>
            </div>
            <Field label="Scopes (space-separated; optional)">
              <input className={inputCls + ' font-mono text-xs'} value={String(config.oauth_scopes ?? '')} onChange={(e) => setConfig((c) => ({ ...c, oauth_scopes: e.target.value }))} placeholder="repo read:user" />
            </Field>
          </div>
        )}

        {(entry?.config ?? []).map((f) => {
          if (f.type === 'secret') {
            if (authType === 'oauth2') return null
            const alreadySet = conn?.secret_fields?.includes(f.name) ?? false
            return (
              <Field key={f.name} label={`${f.name} (secret)${alreadySet ? ' · configured' : ''}`}>
                <input
                  type="password"
                  autoComplete="new-password"
                  className={inputCls + ' font-mono text-xs'}
                  value={secrets[f.name] ?? ''}
                  onChange={(e) => setSecrets((s) => ({ ...s, [f.name]: e.target.value }))}
                  placeholder={alreadySet ? 'Leave blank to keep existing secret' : (f.doc || 'Enter secret value')}
                />
                {f.doc && <p className="mt-1 text-xs text-mute">{f.doc}</p>}
              </Field>
            )
          }
          const val = config[f.name]
          return (
            <Field key={f.name} label={f.name}>
              <input
                className={inputCls + ' font-mono text-xs'}
                value={val == null ? '' : String(val)}
                onChange={(e) => setConfig((c) => {
                  const next = { ...c }
                  if (e.target.value === '') delete next[f.name]
                  else next[f.name] = f.type === 'int' ? Number(e.target.value) : e.target.value
                  return next
                })}
                placeholder={f.default != null ? String(f.default) : ''}
              />
              {f.doc && <p className="mt-1 text-xs text-mute">{f.doc}</p>}
            </Field>
          )
        })}

        <Field label="Allowed domains (optional; auto-derived from base_url when empty)">
          <input
            className={inputCls + ' font-mono text-xs'}
            value={domains}
            onChange={(e) => setDomains(e.target.value)}
            placeholder="api.github.com"
          />
        </Field>
      </div>
    </Modal>
  )
}

export default function Connections({ bare = false }: { bare?: boolean }) {
  const qc = useQueryClient()
  const role = useRole()
  const canConfigure = role === 'owner' || role === 'editor'
  const [editing, setEditing] = useState<ExtensionConnection | null | undefined>(undefined)
  const [deleting, setDeleting] = useState<ExtensionConnection | null>(null)

  const { data: connResp } = useQuery({
    queryKey: ['connections'],
    queryFn: () => api.get<{ connections: ExtensionConnection[] }>(wsPath('/api/v1/connections')),
  })
  const { data: extResp } = useQuery({
    queryKey: ['extensions'],
    queryFn: () => api.get<{ extensions: ExtensionInfo[] }>('/api/v1/extensions'),
  })

  const del = useMutation({
    mutationFn: (id: string) => api.del(`/api/v1/connections/${id}`),
    onSuccess: () => { qc.invalidateQueries({ queryKey: ['connections'] }); setDeleting(null) },
  })
  const startOAuth = useMutation({
    mutationFn: (id: string) => api.post<{ authorize_url: string }>(`/api/v1/connections/${id}/oauth/start`, {}),
    onSuccess: (r) => { window.location.assign(r.authorize_url) },
  })
  const revokeOAuth = useMutation({
    mutationFn: (id: string) => api.post(`/api/v1/connections/${id}/oauth/revoke`, {}),
    onSuccess: () => { qc.invalidateQueries({ queryKey: ['connections'] }) },
  })

  const connections = connResp?.connections ?? []
  const extensions = (extResp?.extensions ?? []).filter((e) => !e.interface)

  return (
    <div className={bare ? 'space-y-4' : 'mx-auto max-w-5xl space-y-4 px-6 py-6'}>
      <PageHeader
        title="Connections"
        actions={canConfigure && (
          <Button variant="primary" onClick={() => setEditing(null)}>New connection</Button>
        )}
      >
        <p className="text-xs text-mute">Configure credentials and settings per extension. Instances and applications bind by connection name without picking from a global secret pool.</p>
      </PageHeader>

      {connections.length === 0 ? (
        <EmptyState
          icon={<Plug className="h-5 w-5" />}
          title="No extension connections yet"
          description="Create a named connection for an extension (e.g. github-prod) to store its credentials and allowed domains in one place."
          action={canConfigure ? <Button variant="primary" onClick={() => setEditing(null)}>New connection</Button> : undefined}
        />
      ) : (
        <div className="divide-y divide-line rounded-[4px] border border-line">
          {connections.map((c) => (
            <div key={c.id} className="flex flex-wrap items-center justify-between gap-3 px-4 py-3 text-sm">
              <div className="min-w-0 space-y-1">
                <div className="flex flex-wrap items-center gap-2">
                  <span className="font-mono font-medium text-ink">{c.name}</span>
                  <Tag>{c.extension_family}</Tag>
                  <Tag>{c.auth_type}</Tag>
                  {c.auth_type === 'oauth2' && <Tag>{String(c.config?.oauth_status ?? 'pending')}</Tag>}
                  {c.secret_fields.length > 0 && <Tag>{c.secret_fields.length} secret{c.secret_fields.length === 1 ? '' : 's'}</Tag>}
                </div>
                <div className="flex flex-wrap items-center gap-3 text-xs text-mute">
                  <span className="font-mono">{c.source}</span>
                  {c.allowed_domains.length > 0 && <span>domains: {c.allowed_domains.join(', ')}</span>}
                  <span>updated {fmtTime(c.updated_at)}</span>
                </div>
              </div>
              {canConfigure && (
                <div className="flex items-center gap-2">
                  {c.auth_type === 'oauth2' && (
                    <>
                      <Button variant="primary" disabled={startOAuth.isPending} onClick={() => startOAuth.mutate(c.id)}>
                        <SwapLabel show={c.config?.oauth_status === 'connected' ? 'Re-authorize' : 'Authorize'} options={['Authorize', 'Re-authorize']} />
                      </Button>
                      {c.config?.oauth_status === 'connected' && (
                        <Button disabled={revokeOAuth.isPending} onClick={() => revokeOAuth.mutate(c.id)}>Disconnect</Button>
                      )}
                    </>
                  )}
                  <Button onClick={() => setEditing(c)}>Edit</Button>
                  <Button variant="danger" onClick={() => setDeleting(c)}>Delete</Button>
                </div>
              )}
            </div>
          ))}
        </div>
      )}

      {editing !== undefined && (
        <ConnectionForm conn={editing} entries={extensions} onClose={() => setEditing(undefined)} />
      )}
      {deleting && (
        <Confirm
          title={`Delete connection ${deleting.name}?`}
          confirm="Delete"
          pending="Deleting…"
          tone="danger"
          action={() => del.mutateAsync(deleting.id)}
          onClose={() => setDeleting(null)}
        >
          Instances or applications referencing this connection will fail to create until updated.
        </Confirm>
      )}
    </div>
  )
}
