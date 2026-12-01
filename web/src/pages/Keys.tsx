import { Link, useNavigate } from 'react-router-dom'
import { useState } from 'react'
import { useMutation, useQuery, useQueryClient } from '@tanstack/react-query'
import { api, APIKey, Application, wsPath } from '../api'
import { Button, Confirm, EmptyRow, PageHeader } from '../components/ui'
import { fmtTime } from '../format'
import { allowedSummary } from '../activity'

export default function Keys({ bare }: { bare?: boolean }) {
  const nav = useNavigate()
  const qc = useQueryClient()
  const [revoking, setRevoking] = useState<APIKey | null>(null)
  const { data } = useQuery({
    queryKey: ['keys'],
    queryFn: () => api.get<{ keys: APIKey[] }>(wsPath('/api/v1/keys')),
  })
  const applications = useQuery({
    queryKey: ['applications'],
    queryFn: () => api.get<{ applications: Application[] }>(wsPath('/api/v1/applications')),
    enabled: (data?.keys ?? []).some((k) => !!k.application_id),
  })
  const revoke = useMutation({
    mutationFn: (id: string) => api.del(`/api/v1/keys/${id}`),
    onSuccess: () => qc.invalidateQueries({ queryKey: ['keys'] }),
  })
  const appName = (id: string) => applications.data?.applications.find((a) => a.id === id)?.name ?? id.slice(0, 12)

  return (
    <div>
      {bare && <div className="ws-pane-bar"><span className="ws-pane-title">API keys</span><span className="ws-pane-actions"><Button variant="primary" onClick={() => nav('/keys/new')}>New key</Button></span></div>}
      {!bare && <PageHeader title="API keys" actions={<Button variant="primary" onClick={() => nav('/keys/new')}>New key</Button>} />}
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
                    ? <Link to={`/applications/${k.application_id}`} className="link font-mono text-xs">application · {appName(k.application_id)} · {k.develop ? 'development' : 'invoke'}</Link>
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

      {revoking && (
        <Confirm tone="danger" title={`Revoke key ${revoking.name}?`} confirm="Revoke" pending="Revoking…"
          action={() => revoke.mutateAsync(revoking.id)} onClose={() => setRevoking(null)}>
          <p className="text-sm text-body">This cannot be undone.</p>
        </Confirm>
      )}
    </div>
  )
}
