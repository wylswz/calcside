import { useMemo, useState } from 'react'
import { useSearchParams } from 'react-router-dom'
import { useQuery } from '@tanstack/react-query'
import { api, AuditEvent, Instance, wsPath } from '../api'
import { callOutcome } from '../activity'
import { Button, ListPage, inputCls } from '../components/ui'
import { Select } from '../ui/core'
import { CallRows } from '../components/CallTable'

const PAGE = 50

type OutcomeFilter = 'all' | 'denied' | 'failed'
const OUTCOMES: readonly OutcomeFilter[] = ['all', 'denied', 'failed']

// Filters live in the URL (?instance_id=…&exec_id=…&outcome=…) so links
// from other pages land filtered and Back restores them. The audit API
// filters by instance and exec only; the outcome filter narrows the page
// that was fetched, and the toolbar says so instead of pretending to
// count every matching event.
export default function Audit() {
  const [params, setParams] = useSearchParams()
  const instFilter = params.get('instance_id') ?? ''
  const execFilter = params.get('exec_id') ?? ''
  const rawOutcome = params.get('outcome') as OutcomeFilter | null
  const outcome: OutcomeFilter = rawOutcome && OUTCOMES.includes(rawOutcome) ? rawOutcome : 'all'
  const [page, setPage] = useState(0)
  const [cursors, setCursors] = useState<(string | undefined)[]>([undefined])

  const setFilter = (key: 'instance_id' | 'exec_id' | 'outcome', value: string) => {
    setParams((p) => {
      const next = new URLSearchParams(p)
      if (value && !(key === 'outcome' && value === 'all')) next.set(key, value)
      else next.delete(key)
      return next
    }, { replace: true })
    if (key !== 'outcome') { setPage(0); setCursors([undefined]) }
  }

  const before = cursors[page]
  const q = new URLSearchParams()
  if (instFilter) q.set('instance_id', instFilter)
  if (execFilter) q.set('exec_id', execFilter)
  q.set('limit', String(PAGE + 1)) // fetch one extra to know if there's a next page
  if (before) q.set('before', before)

  const { data } = useQuery({
    queryKey: ['audit', instFilter, execFilter, before],
    queryFn: () => api.get<{ events: AuditEvent[] }>(wsPath(`/api/v1/audit?${q}`)),
  })
  const { data: instData } = useQuery({
    queryKey: ['instances'],
    queryFn: () => api.get<{ instances: Instance[] }>(wsPath('/api/v1/instances')),
  })
  const instances = useMemo(
    () => new Map((instData?.instances ?? []).map((i) => [i.id, i])),
    [instData],
  )
  const all = (data?.events ?? []).slice(0, PAGE)
  const events = outcome === 'all' ? all : all.filter((e) => callOutcome(e) === outcome)
  const hasNext = (data?.events ?? []).length > PAGE
  const pageFiltered = outcome !== 'all'

  const next = () => {
    const last = all[all.length - 1]
    if (!last) return
    const nextCursors = cursors.slice(0, page + 1)
    nextCursors.push(last.ts)
    setCursors(nextCursors)
    setPage(page + 1)
  }
  const prev = () => setPage(Math.max(0, page - 1))

  return (
    <ListPage title="Audit" count={events.length}
      toolbar={<div className="list-filters">
        <input className={inputCls + ' !h-[26px] !w-56 max-w-full !py-0 font-mono'} value={instFilter} onChange={(e) => setFilter('instance_id', e.target.value)} placeholder="Instance ID ins_…" aria-label="Instance ID" />
        <input className={inputCls + ' !h-[26px] !w-56 max-w-full !py-0 font-mono'} value={execFilter} onChange={(e) => setFilter('exec_id', e.target.value)} placeholder="Exec ID exe_…" aria-label="Exec ID" />
        <Select
          ariaLabel="Outcome (filters the current page)"
          size="sm"
          className="w-32"
          value={outcome}
          onChange={(v) => setFilter('outcome', v)}
          options={[
            { value: 'all', label: 'All outcomes' },
            { value: 'denied', label: 'Denied' },
            { value: 'failed', label: 'Failed' },
          ]}
        />
      </div>}
      status={<>
        <Button size="xs" onClick={prev} disabled={page === 0}>← Prev</Button>
        <span className="font-mono">page {page + 1}{hasNext ? ' · more' : ''}</span>
        <Button size="xs" onClick={next} disabled={!hasNext}>Next →</Button>
        {/* the count beside the title stays a plain number so the filters
            never shift (S3); the page-only scope is stated here */}
        {pageFiltered && <span>{outcome === 'denied' ? 'Denied' : 'Failed'} only: {events.length} of {all.length} events on this page</span>}
      </>}>
      {data && pageFiltered && events.length === 0 && all.length > 0 && (
        <p className="px-4 py-3 text-xs text-sec">
          No {outcome} calls among the {all.length} events on this page.{hasNext ? ' Use Next to look at older events.' : ''}
        </p>
      )}
      <CallRows events={events} instances={instances} showInstance />
    </ListPage>
  )
}
