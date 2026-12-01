import { useState } from 'react'
import { Button, SwapLabel } from './ui'
import { claudeCodeSnippet, cursorSnippet, devinSnippet, headerSnippet, mcpURL, opencodeSnippet } from '../mcpSnippets'

// CopyButton is the standalone copy control — for surfaces that place
// the action in a toolbar/pane head next to content they already own.
export function CopyButton({ text, size }: { text: string; size?: 'sm' | 'xs' }) {
  const [copiedText, setCopiedText] = useState<string | null>(null)
  const [error, setError] = useState('')
  const copy = async () => {
    setError('')
    try {
      await navigator.clipboard.writeText(text)
      setCopiedText(text)
    } catch {
      setError('Copy failed. Select the text to copy.')
    }
  }
  return (
    <span className="inline-flex min-w-0 items-center gap-2">
      <Button variant="ghost" size={size} onClick={copy}><SwapLabel show={copiedText === text ? 'Copied' : 'Copy'} options={['Copy', 'Copied']} /></Button>
      <span className="sr-only" role="status">{error}</span>
    </span>
  )
}

// CopyBlock renders copyable text (secret or client snippet) with a
// copy button — one component for every "copy this once" surface.
export function CopyBlock({ text, mono, preClassName = '' }: { text: string; mono?: boolean; preClassName?: string }) {
  const [copiedText, setCopiedText] = useState<string | null>(null)
  const [error, setError] = useState('')
  const copy = async () => {
    setError('')
    try {
      await navigator.clipboard.writeText(text)
      setCopiedText(text)
    } catch {
      setError('Copy failed. Select the text to copy.')
    }
  }
  return (
    <div className="min-w-0">
      <div className="flex min-w-0 items-start gap-2">
        <pre className={`pre min-w-0 flex-1 overflow-auto break-all ${mono ? 'border-ink' : ''} ${preClassName}`}>{text}</pre>
        <Button onClick={copy}><SwapLabel show={copiedText === text ? 'Copied' : 'Copy'} options={['Copy', 'Copied']} /></Button>
      </div>
      <div className="min-h-5 text-xs text-warn-text" role="status">{error}</div>
    </div>
  )
}

// MCPGuide shows the connect instructions next to the secret; url
// defaults to the workspace endpoint, or the instance endpoint when
// the key is bound to one instance.
export function MCPGuide({ secret, url, note }: { secret: string; url?: string; note?: string }) {
  const endpoint = url ?? mcpURL(window.location.origin)
  const tabs: { label: string; text: string; hint?: string }[] = [
    { label: 'Claude Code', text: claudeCodeSnippet(endpoint, secret) },
    { label: 'Cursor / VS Code', text: cursorSnippet(endpoint, secret) },
    { label: 'Devin', text: devinSnippet(endpoint, secret), hint: 'Cloud: Customize → MCPs → Add custom MCP. CLI: .devin/mcp_config.json' },
    { label: 'OpenCode', text: opencodeSnippet(endpoint, secret), hint: 'opencode.json(c)' },
    { label: 'Any client', text: `URL: ${endpoint}\n${headerSnippet(secret)}` },
  ]
  const [tab, setTab] = useState(0)
  return (
    <div className="space-y-2">
      {note && <p className="text-xs text-sec">{note}</p>}
      <p className="text-xs text-sec">
        MCP endpoint: <code className="font-mono text-ink">{endpoint}</code>
      </p>
      <div className="flex flex-wrap gap-1 border-b border-line">
        {tabs.map(({ label }, i) => (
          <button key={label}
            className={`-mb-px border-b-2 px-3 py-1.5 text-xs font-medium ${i === tab ? 'border-accent text-ink' : 'border-transparent text-mute hover:text-ink'}`}
            onClick={() => setTab(i)}>{label}</button>
        ))}
      </div>
      {tabs[tab].hint && <p className="text-xs text-sec">{tabs[tab].hint}</p>}
      <CopyBlock text={tabs[tab].text} />
    </div>
  )
}
