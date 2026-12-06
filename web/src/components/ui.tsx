import React from 'react'
import * as Dialog from '@radix-ui/react-dialog'
import * as DropdownMenu from '@radix-ui/react-dropdown-menu'
import {
  ArrowLeft, ChevronRight, Code2, Download, Eye, FastForward, FileText, Folder,
  Monitor, MoreHorizontal, Play, Plus, RefreshCw, Smartphone, Square, Upload,
} from 'lucide-react'
import type { InstanceStatus } from '../api'
import type { Outcome, RunBy } from '../activity'
import { fmtCountdown } from '../format'

import { expiringSoon } from '../nextStep'
// Three signals, each with one meaning and a redundant shape:
//   denied  — red square:   the boundary refused something
//   failed  — yellow triangle: a run or call errored, or time runs out
//   you     — blue circle:  things you did, things you can act on
// Normal outcomes (ok, running, allow) are never coloured.
export type Signal = 'denied' | 'failed' | 'you' | 'live'

const signalFill: Record<Signal, string> = { denied: 'fill-danger', failed: 'fill-warn-text', you: 'fill-accent', live: 'fill-live' }
const signalText: Record<Signal, string> = { denied: 'text-danger', failed: 'text-warn-text', you: 'text-accent', live: 'text-live' }

export function SignalMark({ signal, className = '' }: { signal: Signal; className?: string }) {
  return (
    <svg viewBox="0 0 10 10" className={`h-2 w-2 shrink-0 ${className}`} aria-hidden>
      {signal === 'you' && <circle cx="5" cy="5" r="5" className={signalFill[signal]} />}
      {signal === 'denied' && <rect x="0.75" y="0.75" width="8.5" height="8.5" className={signalFill[signal]} />}
      {signal === 'failed' && <polygon points="5,0 10,10 0,10" className={signalFill[signal]} />}
      {signal === 'live' && <circle cx="5" cy="5" r="4" className={signalFill[signal]} />}
    </svg>
  )
}

// OutcomeBadge renders a call or run outcome; ok is neutral text, the
// others carry their signal.
export function OutcomeBadge({ outcome, label }: { outcome: Outcome; label?: string }) {
  if (outcome === 'ok') {
    return <span className="whitespace-nowrap text-xs text-sec">{label ?? 'ok'}</span>
  }
  return (
    <span className={`inline-flex items-center gap-1.5 whitespace-nowrap text-xs font-medium ${signalText[outcome]}`}>
      <SignalMark signal={outcome} />
      {label ?? outcome}
    </span>
  )
}

// RunByBadge marks who started a run; only "you" is a signal.
export function RunByBadge({ runBy }: { runBy: RunBy }) {
  if (runBy === 'you') {
    return (
      <span className="inline-flex items-center gap-1.5 whitespace-nowrap text-xs font-medium text-accent">
        <SignalMark signal="you" />
        you
      </span>
    )
  }
  return <span className="whitespace-nowrap text-xs text-sec">{runBy === 'agent' ? 'agent' : '—'}</span>
}

const statusText: Record<InstanceStatus, string> = {
  running: 'running',
  expired: 'expired',
  lost: 'lost',
  deleted: 'deleted',
}

// StatusText renders the instance status plainly — running is the
// common case and stays uncoloured.
export function StatusText({ status }: { status: InstanceStatus }) {
  return <span className="whitespace-nowrap text-xs text-sec">{statusText[status]}</span>
}

// TimeLeft renders the countdown to expiry; under two minutes it becomes
// a failed/expiring signal.
export function TimeLeft({ expiresAt }: { expiresAt: string }) {
  const ms = new Date(expiresAt).getTime() - Date.now()
  if (ms <= 0) return <span className="whitespace-nowrap text-xs text-mute">expired</span>
  const text = fmtCountdown(expiresAt)
  if (ms < 2 * 60 * 1000) {
    return (
      <span className="inline-flex items-center gap-1.5 whitespace-nowrap text-xs font-medium text-warn-text">
        <SignalMark signal="failed" />
        {text} left
      </span>
    )
  }
  return <span className="whitespace-nowrap text-xs text-sec">{text} left</span>
}

const iconMap = {
  preview: Eye,
  download: Download,
  upload: Upload,
  refresh: RefreshCw,
  back: ArrowLeft,
  folder: Folder,
  file: FileText,
  code: Code2,
  play: Play,
  stop: Square,
  desktop: Monitor,
  mobile: Smartphone,
  chevron: ChevronRight,
  plus: Plus,
  more: MoreHorizontal,
  'run-all': FastForward,
} as const

export function Icon({ name, className = '' }: { name: keyof typeof iconMap; className?: string }) {
  const Cmp = iconMap[name]
  return <Cmp strokeWidth={1.5} className={`h-4 w-4 shrink-0 ${className}`} aria-hidden="true" />
}

export function Tag({ children }: { children: React.ReactNode }) {
  return <span className="inline-block rounded-[4px] border border-line bg-surface px-1.5 py-px font-mono text-[11px] leading-4 text-sec">{children}</span>
}

// SwapLabel keeps a control the same width while its label changes
// (Copy/Copied, Run/Running…): every option occupies the same grid cell
// and only the current one is visible.
export function SwapLabel({ show, options }: { show: string; options: readonly string[] }) {
  return <span className="swap-label">{options.map((o) => <span key={o} data-on={o === show}>{o}</span>)}</span>
}

// RevealNew offers the rows a held list is keeping back (S5) in a slot
// wide enough for every count, so appearing never moves the filters or
// the primary action beside it (S3/S4). Counts stop at 999+ so the width
// stays bounded.
export function RevealNew({ count, moved, onClick }: { count: number; moved: boolean; onClick: () => void }) {
  const label = count > 0 ? `Show ${count > 999 ? '999+' : count} new` : 'Show latest'
  const options = ['Show latest', 'Show 999+ new']
  if (!options.includes(label)) options.push(label)
  return (
    <button className="whitespace-nowrap text-btn tabular-nums" style={{ visibility: count || moved ? 'visible' : 'hidden' }} onClick={onClick}>
      <SwapLabel show={label} options={options} />
    </button>
  )
}

// Button forwards its ref so headless primitives (menu triggers) can
// position against it and return focus to it.
export const Button = React.forwardRef<HTMLButtonElement, React.ButtonHTMLAttributes<HTMLButtonElement> & { variant?: 'primary' | 'danger' | 'ghost'; size?: 'sm' | 'xs' }>(
  function Button({ variant, size, className, ...rest }, ref) {
    // Material (fill, edge, border, motion) comes from material.css;
    // these classes only set the IDE control metrics.
    const base = 'inline-flex items-center justify-center gap-1.5 whitespace-nowrap font-medium disabled:pointer-events-none '
    const sz = size === 'sm' ? 'h-6 px-2.5 text-xs' : size === 'xs' ? '' : 'h-7 px-3 text-[13px]'
    return <button ref={ref} data-ui="button" data-variant={variant ?? 'default'} data-size={size ?? 'md'} className={base + sz + (className ? ' ' + className : '')} {...rest} />
  },
)

export function Field({ label, children }: { label: string; children: React.ReactNode }) {
  return (
    <label className="block">
      <span className="mb-1.5 block text-xs font-medium text-sec">{label}</span>
      {children}
    </label>
  )
}

export const inputCls = 'input'

// PageHeader: a strong title, an optional lede, actions at the baseline.
// No numbers, no eyebrows — hierarchy comes from the content.
export function PageHeader({ title, children, actions }: {
  title: React.ReactNode
  children?: React.ReactNode
  actions?: React.ReactNode
}) {
  return (
    <div className="mb-8 flex flex-wrap items-end gap-x-8 gap-y-4">
      <div className="min-w-0 flex-1">
        <h1 className="text-[30px] font-semibold leading-[36px] tracking-tight text-ink">{title}</h1>
        {children && <p className="mt-3 max-w-3xl text-sm leading-[22px] text-sec">{children}</p>}
      </div>
      {actions && <div className="flex items-center gap-2">{actions}</div>}
    </div>
  )
}

// ListPage is the one frame for list/settings surfaces: a 40px toolbar
// (title, count, inline filters, primary action right) over full-bleed
// content and an optional 28px status bar. Tables inside drop their
// outer card and read as flush hairline rows.
export function ListPage({ title, count, actions, toolbar, children, status }: {
  title: React.ReactNode
  count?: React.ReactNode
  actions?: React.ReactNode
  toolbar?: React.ReactNode
  children: React.ReactNode
  status?: React.ReactNode
}) {
  return (
    <div className="list-page">
      <div className="list-toolbar">
        <h1 className="list-title">{title}</h1>
        {count != null && count !== '' && <span className="list-count">{count}</span>}
        {toolbar}
        {actions && <div className="list-actions">{actions}</div>}
      </div>
      <div className="list-body">{children}</div>
      {status && <div className="list-status">{status}</div>}
    </div>
  )
}

// SectionTitle groups related controls without adding another surface edge.
export function SectionTitle({ children, aside, className = '' }: { children: React.ReactNode; aside?: React.ReactNode; className?: string }) {
  return (
    <div data-ui="section-title" className={`mb-3 flex items-center gap-3 ${className}`}>
      <h3 className="text-sm font-semibold text-ink">{children}</h3>
      {aside && <div className="ml-auto flex items-center gap-3 text-xs">{aside}</div>}
    </div>
  )
}

// Notice tones follow the signals: 'warning' is yellow (failed),
// everything else a plain ruled box. Red is reserved for denials.
export function Notice({ tone = 'neutral', children }: { tone?: 'warning' | 'neutral'; children: React.ReactNode }) {
  const bar = { warning: 'border-warn', neutral: 'border-line-strong' }[tone]
  const text = tone === 'warning' ? 'text-warn-text' : 'text-body'
  return <div className={`border-l-4 bg-surface px-4 py-3 text-sm ${bar} ${text}`}>{children}</div>
}

export function EmptyRow({ cols, children }: { cols: number; children: React.ReactNode }) {
  return (
    <tr>
      <td colSpan={cols} className="!py-10 text-center text-sm text-mute">
        {children}
      </td>
    </tr>
  )
}

export function Loading({ label = 'loading' }: { label?: string }) {
  return (
    <div className="flex items-center gap-3 text-sm text-mute">
      <span className="inline-block h-3 w-3 motion-safe:animate-spin border-2 border-mute border-t-transparent rounded-full" aria-hidden />
      {label}
    </div>
  )
}

const focusable = 'a[href], button:not([disabled]), input:not([disabled]), select:not([disabled]), textarea:not([disabled]), [tabindex]:not([tabindex="-1"])'

// returnFocus remembers where focus came from (C1 in
// docs/interaction-stability.md). If the opener is gone by the time the
// dialog closes (its row was removed), focus moves to the nearest control
// after it, then before it, then to the page, never to <body>.
function returnFocus(): () => void {
  const active = document.activeElement
  const opener = active instanceof HTMLElement && active !== document.body ? active : null
  if (!opener) return () => document.querySelector<HTMLElement>('main')?.focus()
  const scope = opener.closest<HTMLElement>('tbody, ul, ol, section, main') ?? document.body
  const all = Array.from(scope.querySelectorAll<HTMLElement>(focusable))
  const i = all.indexOf(opener)
  const near = i < 0 ? [] : [...all.slice(i + 1), ...all.slice(0, i).reverse()]
  return () => {
    const target = opener.isConnected ? opener : near.find((el) => el.isConnected && !el.matches(':disabled')) ?? document.querySelector<HTMLElement>('main')
    target?.focus()
  }
}

// ModalClose carries the dialog's guarded close: it asks before discarding
// edits exactly like Escape, an outside click and the header × do (C2).
const ModalClose = React.createContext<(() => void) | null>(null)

// ModalCancel is the footer Cancel button. It goes through the guarded
// close, so a footer Cancel can never drop edits silently (C2/F2).
export function ModalCancel({ children = 'Cancel', disabled }: { children?: React.ReactNode; disabled?: boolean }) {
  const close = React.useContext(ModalClose)
  return <Button onClick={() => close?.()} disabled={disabled}>{children}</Button>
}

// Choices made through custom controls never fire `input` in the dialog's
// DOM: Radix Select items live in a portal, Radix checkboxes/radios/switches
// are buttons. React events still bubble through portals, so a choice is
// recognised by its role on pointer/keyboard activation.
const choiceRoles = '[role="option"], [role="checkbox"], [role="radio"], [role="switch"], [role="menuitemradio"], [role="menuitemcheckbox"]'
const isChoice = (t: EventTarget | null) => t instanceof Element && !!t.closest(choiceRoles)
const firstField = 'input:not([disabled]):not([type="hidden"]), textarea:not([disabled]), select:not([disabled]), [role="combobox"]:not([disabled])'

// Modal is a Radix dialog: focus is trapped and returned (C1), the title
// labels it, and it is anchored at the top so content changes grow it
// downwards without moving what is above (S3). Escape, an outside click,
// the header × and a footer ModalCancel close it, except once the user has
// typed or chosen anything in it (Select choices included): then they ask
// first, in place over the dialog, with the rest of the dialog inert (C2).
// dirty overrides the detection: true for content that cannot be had again
// (a one-time secret, with a discardPrompt saying what would be lost),
// false where nothing is lost. Opening focuses the first field, or the
// dialog itself, never the ×.
export function Modal({ title, onClose, children, footer, wide, dirty: dirtyProp, placement = 'center', bodyClassName = '', discardPrompt = 'Discard unsaved changes?', discardConfirm = 'Discard' }: {
  title: string
  onClose: () => void
  children: React.ReactNode
  footer?: React.ReactNode
  wide?: boolean
  bodyClassName?: string
  dirty?: boolean
  placement?: 'center' | 'left'
  discardPrompt?: string
  discardConfirm?: string
}) {
  const [restore] = React.useState(returnFocus)
  const [edited, setEdited] = React.useState(false)
  const dirty = dirtyProp ?? edited
  const [discarding, setDiscarding] = React.useState(false)
  const resume = React.useRef<HTMLElement | null>(null)
  const lastFocused = React.useRef<HTMLElement | null>(null)
  const asking = React.useRef(false)
  // An outside click reports both the pointer and the focus leaving; only
  // the first may ask, and the field to resume is the last one edited in
  // the dialog, not whatever holds focus after the click.
  const ask = () => {
    if (asking.current) return
    asking.current = true
    const active = document.activeElement
    resume.current = lastFocused.current?.isConnected ? lastFocused.current
      : active instanceof HTMLElement ? active : null
    setDiscarding(true)
  }
  const keep = () => {
    asking.current = false
    setDiscarding(false)
    window.setTimeout(() => resume.current?.focus(), 0)
  }
  const requestClose = () => { if (dirty) ask(); else onClose() }
  const surface = React.useRef<HTMLDivElement>(null)
  const body = React.useRef<HTMLDivElement>(null)
  const inert = discarding ? { inert: '' } : {}
  return (
    <Dialog.Root open onOpenChange={(open) => { if (!open) onClose() }}>
      <Dialog.Portal>
        <Dialog.Overlay data-ui="dialog-overlay" data-placement={placement} />
        <Dialog.Content ref={surface} data-ui="dialog-surface" aria-describedby={undefined} data-placement={placement} className={`outline-none ${wide ? 'max-w-5xl' : 'max-w-xl'}`}
          onOpenAutoFocus={(e) => {
            e.preventDefault()
            const field = body.current?.querySelector<HTMLElement>(firstField)
            ;(field ?? surface.current)?.focus()
          }}
          onEscapeKeyDown={(e) => { if (!dirty) return; e.preventDefault(); if (asking.current) keep(); else ask() }}
          onInteractOutside={(e) => { if (!dirty) return; e.preventDefault(); ask() }}
          onCloseAutoFocus={(e) => { e.preventDefault(); restore() }}>
          <div className="flex items-center justify-between border-b border-line px-6 py-4" {...inert}>
            <Dialog.Title className="text-lg font-semibold tracking-tight text-ink">{title}</Dialog.Title>
            <button data-ui="dialog-close" aria-label="Close" onClick={requestClose}>&times;</button>
          </div>
          <div ref={body} className="flex min-h-0 flex-col" onInputCapture={() => setEdited(true)}
            onPointerUpCapture={(e) => { if (isChoice(e.target)) setEdited(true) }}
            onKeyDownCapture={(e) => { if ((e.key === 'Enter' || e.key === ' ') && isChoice(e.target)) setEdited(true) }}
            onFocusCapture={(e) => { if (e.target instanceof HTMLElement && body.current?.contains(e.target)) lastFocused.current = e.target }}
            {...inert}>
            <ModalClose.Provider value={requestClose}>
              <div className={`overflow-y-auto px-6 py-5${bodyClassName ? ` ${bodyClassName}` : ''}`}>{children}</div>
              {footer && <div className="flex items-center gap-2 border-t border-line px-6 py-4">{footer}</div>}
            </ModalClose.Provider>
          </div>
          {discarding && (
            <div data-ui="dialog-discard" role="alertdialog" aria-label={discardPrompt}>
              <div>
                <p className="text-sm font-semibold text-ink">{discardPrompt}</p>
                <div className="mt-4 flex justify-end gap-2">
                  <Button autoFocus onClick={keep}>Keep editing</Button>
                  <Button variant="danger" onClick={onClose}>{discardConfirm}</Button>
                </div>
              </div>
            </div>
          )}
        </Dialog.Content>
      </Dialog.Portal>
    </Dialog.Root>
  )
}

// Confirm asks before an irreversible action (F2) and runs it from the
// dialog, so a double click on the opener cannot act twice (F1). It stays
// open and pending until the action settles, refetch included (P1), so by
// the time focus returns the removed row is gone and focus lands on its
// neighbour (C1). A failure is shown in the footer, where nothing above it
// moves, and the dialog stays open (P5).
export function Confirm({ title, children, confirm, pending, action, onClose, tone }: {
  title: string
  children?: React.ReactNode
  confirm: string
  pending: string
  action: () => Promise<unknown>
  onClose: () => void
  tone?: 'danger'
}) {
  const [busy, setBusy] = React.useState(false)
  const [error, setError] = React.useState('')
  const run = async () => {
    setBusy(true)
    setError('')
    try {
      await action()
      onClose()
    } catch (e) {
      setError(e instanceof Error ? e.message : String(e))
      setBusy(false)
    }
  }
  return (
    <Modal title={title} dirty={false} onClose={() => { if (!busy) onClose() }} footer={
      <div className="flex w-full items-start gap-2">
        <p role="alert" className="mr-auto min-w-0 flex-1 self-center text-xs text-warn-text">{error}</p>
        <Button onClick={onClose} disabled={busy}>Cancel</Button>
        <Button variant={tone === 'danger' ? 'danger' : 'primary'} onClick={run} disabled={busy}><SwapLabel show={busy ? pending : confirm} options={[confirm, pending]} /></Button>
      </div>
    }>
      {children}
    </Modal>
  )
}

// Menu is a Radix dropdown: arrow keys move between items, Escape and an
// outside click close it, and focus returns to the trigger. An item's
// action runs only after the menu has closed and focus is back on the
// trigger, so an item can open a dialog without the closing menu
// dismissing it, and the dialog later returns focus to the trigger.
const MenuAction = React.createContext<(run: () => void) => void>((run) => run())

export function Menu({ trigger, children }: { trigger: React.ReactNode; children: React.ReactNode }) {
  const pending = React.useRef<(() => void) | null>(null)
  const queue = React.useCallback((run: () => void) => { pending.current = run }, [])
  return (
    <DropdownMenu.Root modal={false}>
      <DropdownMenu.Trigger asChild>{trigger}</DropdownMenu.Trigger>
      <DropdownMenu.Portal>
        <DropdownMenu.Content data-ui="menu" align="end" sideOffset={6}
          onCloseAutoFocus={() => {
            const run = pending.current
            pending.current = null
            if (run) window.setTimeout(run, 0)
          }}>
          <MenuAction.Provider value={queue}>{children}</MenuAction.Provider>
        </DropdownMenu.Content>
      </DropdownMenu.Portal>
    </DropdownMenu.Root>
  )
}

export function MenuItem({ onSelect, disabled, tone, children }: { onSelect: () => void; disabled?: boolean; tone?: 'danger'; children: React.ReactNode }) {
  const queue = React.useContext(MenuAction)
  return <DropdownMenu.Item data-ui="menu-item" data-tone={tone} disabled={disabled} onSelect={() => queue(onSelect)}>{children}</DropdownMenu.Item>
}

export function MenuSeparator() {
  return <DropdownMenu.Separator data-ui="menu-separator" />
}

// InstanceStatus is the one status display: dot + label. Live (green)
// for comfortably-running, expiring (yellow) near the TTL end, hollow
// grey for ended.
export function InstanceStatus({ inst, now }: { inst: { status: string; created_at: string; expires_at: string }; now?: number }) {
  const t = now ?? Date.now()
  let dot: React.ReactNode
  let label: string
  if (inst.status === 'running') {
    const left = new Date(inst.expires_at).getTime() - t
    if (expiringSoon(inst, t)) {
      const m = Math.max(0, Math.floor(left / 60000))
      const sec = Math.max(0, Math.floor((left % 60000) / 1000))
      dot = <span className="inline-block h-2 w-2 rounded-full bg-warn" />
      label = `expiring · ${m}:${String(sec).padStart(2, '0')}`
    } else {
      const mins = Math.floor(left / 60000)
      dot = <span className="inline-block h-2 w-2 rounded-full bg-live" />
      label = mins >= 60 ? `live · ${Math.floor(mins / 60)}h ${mins % 60}m left`
        : mins >= 1 ? `live · ${mins}m left`
          : `live · ${Math.max(0, Math.floor(left / 1000))}s left`
    }
  } else if (inst.status === 'pending') {
    dot = <span className="inline-block h-2 w-2 rounded-full bg-warn" />
    label = 'pending · extensions'
  } else if (inst.status === 'lost') {
    dot = <span className="inline-block h-2 w-2 rounded-full bg-warn" />
    label = 'lost · code retained'
  } else if (inst.status === 'expired') {
    dot = <span className="inline-block h-2 w-2 rounded-full border border-mute bg-transparent" />
    label = 'expired'
  } else {
    dot = <span className="inline-block h-2 w-2 rounded-full border border-mute bg-transparent" />
    label = 'ended'
  }
  return <span className="inline-flex items-center gap-1.5 text-xs text-sec">{dot}{label}</span>
}
