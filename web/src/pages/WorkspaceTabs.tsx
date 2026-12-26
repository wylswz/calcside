import { useEffect } from 'react'
import { useParams, useNavigate, Navigate, NavLink } from 'react-router-dom'
import { useQuery, useQueryClient } from '@tanstack/react-query'
import { workspaces, currentWorkspace, setWorkspace, Workspace } from '../api'
import { Loading, Notice } from '../components/ui'
import Members from './Members'
import WorkspaceGeneral from './WorkspaceGeneral'
import Policies from './Policies'
import Secrets from './Secrets'
import Connections from './Connections'
import Environments from './Environments'
import ComputeQuota from './ComputeQuota'
import AccessControl from './AccessControl'
import Providers from './Providers'
import Keys from './Keys'

const tabs = [
  { to: 'general', label: 'General' },
  { to: 'members', label: 'Members' },
  { to: 'access', label: 'Access control' },
  { to: 'environments', label: 'Environments' },
  { to: 'compute', label: 'Compute & quota' },
  { to: 'policies', label: 'Policies' },
  { to: 'connections', label: 'Connections' },
  { to: 'providers', label: 'LLM providers' },
  { to: 'secrets', label: 'Secrets' },
  { to: 'keys', label: 'API keys' },
] as const

// Workspace settings for the current workspace: a left settings nav
// (VS Code settings style) over the active sub-page's ListPage toolbar.
export default function WorkspaceTabs() {
  const { tab = 'general' } = useParams()
  const { data } = useQuery({ queryKey: ['workspaces'], queryFn: workspaces })
  const cur = currentWorkspace()
  const ws: Workspace | undefined = (data ?? []).find((w) => w.id === cur) ?? (data ?? []).find((w) => w.personal)
  if (!ws) return <Loading />
  return (
    <div className="ws-settings">
      <div className="ws-settings-head">
        <span className="ws-settings-name truncate">{ws.name}</span>
        <code className="ws-settings-id">{ws.id}</code>
      </div>
      <div className="ws-settings-body">
        <nav className="ws-settings-nav" aria-label="Workspace settings">
          {tabs.map((t) => (
            <NavLink key={t.to} to={`/workspace/${t.to}`}
              className={({ isActive }) => 'ws-settings-link' + (isActive ? ' is-active' : '')}>
              {t.label}
            </NavLink>
          ))}
        </nav>
        <div className="ws-settings-content">
          {tab === 'general' && <WorkspaceGeneral key={ws.id} ws={ws} />}
          {tab === 'members' && <Members ws={ws} />}
          {tab === 'access' && <AccessControl bare workspaceId={ws.id} />}
          {tab === 'environments' && <Environments bare workspaceId={ws.id} />}
          {tab === 'compute' && <ComputeQuota bare workspaceId={ws.id} />}
          {tab === 'policies' && <Policies bare />}
          {tab === 'connections' && <Connections bare />}
          {tab === 'secrets' && <Secrets bare />}
          {tab === 'providers' && <Providers bare />}
          {tab === 'keys' && <Keys bare />}
          {!tabs.find((t) => t.to === tab) && <Navigate to="/workspace/general" replace />}
        </div>
      </div>
    </div>
  )
}

// WorkspaceRedirect selects /workspaces/:id then opens its settings.
export function WorkspaceRedirect() {
  const { id } = useParams()
  const nav = useNavigate()
  const { data } = useQuery({ queryKey: ['workspaces'], queryFn: workspaces })
  const qc = useQueryClient()
  useEffect(() => {
    if (!data) return // wait for memberships before switching
    if (id && data.find((w) => w.id === id)) {
      setWorkspace(id)
      // scoped lists cached under the previous workspace are stale
      for (const k of ['instances', 'members', 'changes', 'keys', 'policies', 'connections', 'environments', 'workspace-quota', 'workspace-grants', 'authz-check', 'secrets', 'llm-providers']) {
        qc.invalidateQueries({ queryKey: [k] })
      }
    }
    nav('/workspace/general', { replace: true })
  }, [id, data, nav, qc])
  if (data && id && !data.find((w) => w.id === id)) {
    return <Notice tone="warning">That workspace doesn't exist or you don't have access — showing your workspace.</Notice>
  }
  return <Loading />
}
