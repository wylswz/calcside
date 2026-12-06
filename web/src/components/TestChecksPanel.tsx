import { useState } from 'react'
import { CheckCircle2, ChevronDown, ChevronRight, Circle, Clock, Loader2, RefreshCw, XCircle } from 'lucide-react'
import type { components } from '../api/schema'
import { Button, SwapLabel } from './ui'
import { Disclosure } from '../ui/core'

export type TestSuiteRun = components['schemas']['ApplicationTestSuiteRun']
export type TestCaseResult = components['schemas']['ApplicationTestCaseResult']

// TestChecksPanel: GitHub CI / Actions-style checks box used in
// PublishReviewDialog (publish gate) and ApplicationTests (suite summary).
export function TestChecksPanel({
  totalCases,
  suiteRun,
  running,
  disabled,
  onRun,
  onOpenTests,
}: {
  totalCases: number
  suiteRun: TestSuiteRun | null
  running: boolean
  disabled?: boolean
  onRun: () => void
  onOpenTests?: (caseId?: string) => void
}) {
  const [expanded, setExpanded] = useState<Record<string, boolean>>({})

  const toggle = (id: string) => {
    setExpanded((cur) => ({ ...cur, [id]: !cur[id] }))
  }

  const allPassed = !running && suiteRun != null && suiteRun.status === 'passed' && suiteRun.total > 0
  const hasFailed = !running && suiteRun != null && suiteRun.status === 'failed'

  const headerIcon = running ? (
    <Loader2 className="h-4 w-4 shrink-0 text-warn-text motion-safe:animate-spin" strokeWidth={2} aria-hidden="true" />
  ) : allPassed ? (
    <CheckCircle2 className="h-4 w-4 shrink-0 text-live" strokeWidth={2} aria-hidden="true" />
  ) : hasFailed ? (
    <XCircle className="h-4 w-4 shrink-0 text-danger" strokeWidth={2} aria-hidden="true" />
  ) : (
    <Clock className="h-4 w-4 shrink-0 text-mute" strokeWidth={1.75} aria-hidden="true" />
  )

  const headline = running
    ? `Running ${totalCases} test check${totalCases === 1 ? '' : 's'}…`
    : allPassed
      ? `All ${suiteRun!.passed} check${suiteRun!.passed === 1 ? '' : 's'} have passed`
      : hasFailed
        ? `${suiteRun!.failed} failing, ${suiteRun!.passed} successful check${suiteRun!.total === 1 ? '' : 's'}`
        : `${totalCases} test check${totalCases === 1 ? '' : 's'} required before publish`

  const subline = running
    ? 'Executing in fresh candidate session'
    : suiteRun
      ? `${suiteRun.passed}/${suiteRun.total} passed · ${suiteRun.duration_ms}ms`
      : 'Run checks against this candidate digest'

  return (
    <section aria-label="Test checks" className="overflow-hidden rounded-[3px] border border-line bg-paper text-xs">
      {/* GitHub PR Checks header */}
      <div className="flex flex-wrap items-center gap-2.5 border-b border-line bg-surface px-3 py-2.5">
        {headerIcon}
        <div className="min-w-0 flex-[1_1_12rem]">
          <div className="font-semibold text-ink">{headline}</div>
          <div className="font-mono text-[11px] text-sec tabular-nums">{subline}</div>
        </div>
        <div className="ml-auto flex shrink-0 flex-wrap items-center gap-2">
          {onOpenTests && (
            <button type="button" className="text-btn" onClick={() => onOpenTests()}>
              Manage tests
            </button>
          )}
          <Button size="xs" onClick={onRun} disabled={running || disabled} data-testid="run-ci-checks">
            <RefreshCw className="mr-1 h-3 w-3" strokeWidth={1.75} aria-hidden="true" />
            <SwapLabel show={running ? 'Running…' : suiteRun ? 'Re-run checks' : 'Run checks'} options={['Run checks', 'Re-run checks', 'Running…']} />
          </Button>
        </div>
      </div>

      {/* Per-case check rows */}
      {suiteRun && suiteRun.results.length > 0 && (
        <ul className="divide-y divide-line">
          {suiteRun.results.map((r) => {
            const isOpen = expanded[r.case_id] ?? (r.status === 'failed')
            return (
              <li key={r.case_id} className="bg-paper">
                {/* Narrow: the meta group wraps to a second line instead of
                    squeezing the case name to zero width. */}
                <div className="flex flex-wrap items-center gap-x-2 gap-y-1 px-3 py-2">
                  <button
                    type="button"
                    onClick={() => toggle(r.case_id)}
                    className="inline-flex h-4 w-4 shrink-0 items-center justify-center text-mute hover:text-ink"
                    aria-label={isOpen ? `Collapse ${r.case_name}` : `Expand ${r.case_name}`}
                  >
                    {isOpen ? <ChevronDown className="h-3.5 w-3.5" /> : <ChevronRight className="h-3.5 w-3.5" />}
                  </button>
                  {running ? (
                    <Loader2 className="h-3.5 w-3.5 shrink-0 text-warn-text motion-safe:animate-spin" strokeWidth={2} aria-hidden="true" />
                  ) : r.status === 'passed' ? (
                    <CheckCircle2 className="h-3.5 w-3.5 shrink-0 text-live" strokeWidth={2} aria-hidden="true" />
                  ) : (
                    <XCircle className="h-3.5 w-3.5 shrink-0 text-danger" strokeWidth={2} aria-hidden="true" />
                  )}
                  <button
                    type="button"
                    onClick={() => toggle(r.case_id)}
                    className="min-w-[8rem] flex-1 truncate text-left font-medium text-ink hover:underline"
                  >
                    {r.case_name}
                  </button>
                  <span className="ml-auto flex shrink-0 items-center gap-2">
                    {r.error_code && (
                      <span className="rounded-[2px] border border-danger/30 bg-danger/5 px-1.5 py-px font-mono text-[10px] text-danger">
                        {r.error_code}
                      </span>
                    )}
                    <span className="font-mono text-[11px] text-mute tabular-nums">
                      {r.duration_ms}ms · {r.steps} steps
                    </span>
                    {onOpenTests && r.status === 'failed' && (
                      <button type="button" className="link" onClick={() => onOpenTests(r.case_id)}>
                        Edit
                      </button>
                    )}
                  </span>
                </div>

                {isOpen && (
                  <div className="border-t border-line bg-surface/40 px-4 py-2.5 space-y-2.5">
                    {r.error_message && (
                      <div className="rounded-[3px] border border-danger/30 bg-danger/5 px-2.5 py-1.5 font-mono text-[11px] text-danger whitespace-pre-wrap">
                        {r.error_message}
                      </div>
                    )}
                    {r.stdout && (
                      <Disclosure summary="Stdout">
                        <pre className="max-h-40 overflow-auto rounded-[3px] border border-line bg-code p-2 font-mono text-[11px] text-ink">
                          {r.stdout}
                        </pre>
                      </Disclosure>
                    )}
                    {!r.error_message && !r.stdout && (
                      <div className="text-[11px] text-sec">All assertions passed.</div>
                    )}
                  </div>
                )}
              </li>
            )
          })}
        </ul>
      )}

      {!suiteRun && running && (
        <div className="flex items-center gap-2 px-3 py-3 text-sec">
          <Circle className="h-3 w-3 text-mute" aria-hidden="true" />
          <span>Preparing candidate and running {totalCases} test case{totalCases === 1 ? '' : 's'}…</span>
        </div>
      )}
    </section>
  )
}
