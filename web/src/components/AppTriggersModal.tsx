import { useState } from 'react'
import { useMutation, useQuery, useQueryClient } from '@tanstack/react-query'
import { api } from '../api'
import { CopyBlock } from './MCP'
import { Button, Confirm, Field, Modal, SwapLabel, Tag, inputCls } from './ui'
import { Select } from '../ui/core'

interface ApplicationTrigger {
  id: string
  application_id: string
  name: string
  provider: string
  mode: 'webhook' | 'subscription'
  handler: string
  config: Record<string, unknown>
  enabled: boolean
  created_at: string
}

interface TriggerItem {
  trigger: ApplicationTrigger
  webhook_url?: string
}

interface CreateTriggerResp {
  trigger: ApplicationTrigger
  webhook_url?: string
  webhook_secret?: string
}

export function AppTriggersModal({ appId, appName, onClose }: {
  appId: string
  appName: string
  onClose: () => void
}) {
  const qc = useQueryClient()
  const [name, setName] = useState('github-events')
  const [provider, setProvider] = useState<'github' | 'feishu' | 'generic_webhook'>('github')
  const [mode, setMode] = useState<'webhook' | 'subscription'>('webhook')
  const [handler, setHandler] = useState('main')
  const [events, setEvents] = useState('issues, pull_request')
  const [actions, setActions] = useState('opened')
  const [repo, setRepo] = useState('')
  const [created, setCreated] = useState<CreateTriggerResp | null>(null)
  const [deleting, setDeleting] = useState<ApplicationTrigger | null>(null)
  const [err, setErr] = useState('')

  const { data } = useQuery({
    queryKey: ['app-triggers', appId],
    queryFn: () => api.get<{ triggers: TriggerItem[] }>(`/api/v1/applications/${appId}/triggers`),
  })

  const create = useMutation({
    mutationFn: () => {
      const evList = events.split(/[,\n]/).map((s) => s.trim()).filter(Boolean)
      const actList = actions.split(/[,\n]/).map((s) => s.trim()).filter(Boolean)
      const config: Record<string, unknown> = {}
      if (evList.length > 0) config.events = evList
      if (provider === 'github' && actList.length > 0) config.actions = actList
      if (provider === 'github' && mode === 'subscription' && repo.trim()) config.repo = repo.trim()
      return api.post<CreateTriggerResp>(`/api/v1/applications/${appId}/triggers`, {
        name,
        provider,
        mode,
        handler: handler.trim() || 'main',
        config,
      })
    },
    onSuccess: (r) => {
      setErr('')
      setCreated(r)
      qc.invalidateQueries({ queryKey: ['app-triggers', appId] })
    },
    onError: (e: Error) => setErr(e.message),
  })

  const toggle = useMutation({
    mutationFn: (t: ApplicationTrigger) => api.put(`/api/v1/triggers/${t.id}`, { enabled: !t.enabled }),
    onSuccess: () => { qc.invalidateQueries({ queryKey: ['app-triggers', appId] }) },
  })

  const del = useMutation({
    mutationFn: (id: string) => api.del(`/api/v1/triggers/${id}`),
    onSuccess: () => {
      setDeleting(null)
      qc.invalidateQueries({ queryKey: ['app-triggers', appId] })
    },
  })

  const items = data?.triggers ?? []

  return (
    <Modal title={`Triggers · ${appName}`} onClose={onClose} wide footer={
      <Button variant="primary" onClick={onClose}>Done</Button>
    }>
      <div className="space-y-4 text-sm">
        {created && (
          <div className="space-y-2 rounded-[4px] border border-accent/40 bg-accent/5 p-3 text-xs">
            <p className="font-medium text-ink">Trigger created — save the signing secret now (shown once)</p>
            {created.webhook_url && (
              <div>
                <span className="mb-1 block text-mute">Callback URL (paste into {created.trigger.provider})</span>
                <CopyBlock text={created.webhook_url} mono />
              </div>
            )}
            {created.webhook_secret && (
              <div>
                <span className="mb-1 block text-mute">Webhook Secret</span>
                <CopyBlock text={created.webhook_secret} mono />
              </div>
            )}
          </div>
        )}

        <div className="space-y-3 rounded-[4px] border border-line p-3">
          <p className="text-xs font-medium text-ink">Add trigger</p>
          <div className="grid gap-3 sm:grid-cols-2">
            <Field label="Name">
              <input className={inputCls + ' font-mono text-xs'} value={name} onChange={(e) => setName(e.target.value)} placeholder="gh-issues" />
            </Field>
            <Field label="Handler function (top-level entry)">
              <input className={inputCls + ' font-mono text-xs'} value={handler} onChange={(e) => setHandler(e.target.value)} placeholder="main, on_github, on_feishu" />
            </Field>
          </div>
          <div className="grid gap-3 sm:grid-cols-2">
            <Field label="Provider">
              <Select
                ariaLabel="Trigger provider"
                className="w-full"
                value={provider}
                onChange={(v) => {
                  const p = v === 'feishu' ? 'feishu' : v === 'generic_webhook' ? 'generic_webhook' : 'github'
                  setProvider(p)
                  if (p === 'generic_webhook') setMode('webhook')
                  if (p === 'feishu') { setEvents('im.message.receive_v1'); setHandler((h) => h === 'main' ? 'on_feishu' : h) }
                  if (p === 'github') { setEvents('issues, pull_request'); setHandler((h) => h === 'on_feishu' ? 'on_github' : h) }
                }}
                options={[
                  { value: 'github', label: 'GitHub' },
                  { value: 'feishu', label: 'Feishu / Lark' },
                  { value: 'generic_webhook', label: 'Generic Webhook' },
                ]}
              />
            </Field>
            <Field label="Mode">
              <Select
                ariaLabel="Trigger mode"
                className="w-full"
                value={mode}
                onChange={(v) => setMode(v === 'subscription' ? 'subscription' : 'webhook')}
                options={provider !== 'generic_webhook'
                  ? [{ value: 'webhook', label: 'Webhook (HTTP push)' }, { value: 'subscription', label: 'Subscription (pull / stream)' }]
                  : [{ value: 'webhook', label: 'Webhook (HTTP push)' }]}
              />
            </Field>
          </div>
          <div className="grid gap-3 sm:grid-cols-2">
            <Field label="Events (comma-separated, optional)">
              <input className={inputCls + ' font-mono text-xs'} value={events} onChange={(e) => setEvents(e.target.value)} placeholder="issues, pull_request" />
            </Field>
            {provider === 'github' && mode === 'webhook' && (
              <Field label="Actions (comma-separated, optional)">
                <input className={inputCls + ' font-mono text-xs'} value={actions} onChange={(e) => setActions(e.target.value)} placeholder="opened, labeled" />
              </Field>
            )}
            {provider === 'github' && mode === 'subscription' && (
              <Field label="Repository (owner/repo)">
                <input className={inputCls + ' font-mono text-xs'} value={repo} onChange={(e) => setRepo(e.target.value)} placeholder="octocat/hello-world" />
              </Field>
            )}
          </div>
          {err && <p className="text-xs text-warn-text">{err}</p>}
          <div className="flex justify-end">
            <Button variant="primary" disabled={!name.trim() || create.isPending} onClick={() => create.mutate()}>
              <SwapLabel show={create.isPending ? 'Creating…' : 'Create trigger'} options={['Create trigger', 'Creating…']} />
            </Button>
          </div>
        </div>

        <div className="space-y-2">
          <p className="text-xs font-medium text-ink">Configured triggers ({items.length})</p>
          {items.length === 0 ? (
            <p className="text-xs text-mute">No triggers configured yet.</p>
          ) : (
            <div className="divide-y divide-line rounded-[4px] border border-line">
              {items.map(({ trigger: tr, webhook_url }) => (
                <div key={tr.id} className="space-y-2 px-3 py-2.5 text-xs">
                  <div className="flex flex-wrap items-center justify-between gap-2">
                    <div className="flex flex-wrap items-center gap-2">
                      <span className="font-mono font-medium text-ink">{tr.name}</span>
                      <Tag>{tr.provider}</Tag>
                      <Tag>{tr.mode}</Tag>
                      <Tag>{tr.handler || 'main'}()</Tag>
                      <Tag>{tr.enabled ? 'enabled' : 'paused'}</Tag>
                    </div>
                    <div className="flex items-center gap-2">
                      <Button size="sm" disabled={toggle.isPending} onClick={() => toggle.mutate(tr)}>
                        <SwapLabel show={tr.enabled ? 'Pause' : 'Enable'} options={['Pause', 'Enable']} />
                      </Button>
                      <Button size="sm" variant="danger" onClick={() => setDeleting(tr)}>Delete</Button>
                    </div>
                  </div>
                  {webhook_url && (
                    <code className="block break-all font-mono text-mute">{webhook_url}</code>
                  )}
                </div>
              ))}
            </div>
          )}
        </div>
      </div>

      {deleting && (
        <Confirm
          title={`Delete trigger ${deleting.name}?`}
          confirm="Delete"
          pending="Deleting…"
          tone="danger"
          action={() => del.mutateAsync(deleting.id)}
          onClose={() => setDeleting(null)}
        >
          Incoming webhooks to this trigger URL will be rejected immediately.
        </Confirm>
      )}
    </Modal>
  )
}
