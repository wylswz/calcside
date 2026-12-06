import { useEffect, useMemo, useRef, useState } from 'react'
import { useQuery, useQueryClient } from '@tanstack/react-query'
import CodeMirror from '@uiw/react-codemirror'
import { useApplicationEditor } from './editor'
import {
  CheckCircle2,
  Circle,
  FlaskConical,
  Play,
  Plus,
  Trash2,
  XCircle,
} from 'lucide-react'
import { api, wsPath } from '../api'
import type { components } from '../api/schema'
import { Button, Confirm, Loading, Notice, SwapLabel, inputCls } from './ui'
import { WorkStatusbar, WorkView } from './ApplicationWorkView'
import './notebook.css'
import { EmptyState } from '../ui/core'
import { cmTheme } from './codemirror'
import type { TestCaseResult, TestSuiteRun } from './TestChecksPanel'

type TestCase = components['schemas']['ApplicationTestCase']
type TestCaseListResp = components['schemas']['ApplicationTestCaseListResponse']

type CaseDraft = {
  id: string | null // null = unsaved new case
  name: string
  description: string
  code: string
}

const DEFAULT_TEST_CODE = `# Use test.monkey_patch to mock ext/capability side effects,
# call main(...) or helper functions, and assert.* to verify.
#
# def fake_search(query):
#     return {"results": [{"title": "Example"}]}
# test.monkey_patch(target=ext.tavily.search, handler=fake_search)

res = main({"name": "world"})
assert.true(res != None)
`

// A recorded result plus what it was run against, so a newer server run
// replaces it and a later code change marks it stale (F3).
type ResultEntry = {
  result: TestCaseResult
  runAt: string // suite run_at
  version: number // notebook draft version the result belongs to
}

// Navigation that would replace the current draft; held while the
// discard Confirm is open (C2).
type PendingNav = { kind: 'select'; tc: TestCase } | { kind: 'new' }

function newerThan(a: string, b: string): boolean {
  const ta = Date.parse(a)
  const tb = Date.parse(b)
  if (Number.isNaN(ta) || Number.isNaN(tb)) return a > b
  return ta > tb
}

function toDraft(tc: TestCase): CaseDraft {
  return {
    id: tc.id,
    name: tc.name,
    description: tc.description ?? '',
    code: tc.code,
  }
}

function emptyDraft(): CaseDraft {
  return {
    id: null,
    name: '',
    description: '',
    code: DEFAULT_TEST_CODE,
  }
}

function draftPayload(d: CaseDraft): Record<string, unknown> {
  return {
    name: d.name.trim(),
    description: d.description.trim(),
    code: d.code,
  }
}

function validateDraft(d: CaseDraft): string | null {
  if (!d.name.trim()) return 'Test case name is required.'
  if (!d.code.trim()) return 'Test code is required.'
  return null
}

// ApplicationTests: flush workbench Test Cases tab.
// Each test case is a Starlark script using test.monkey_patch to stub
// capability/ext side effects and assert.* to verify behavior.
export function ApplicationTests({
  appId,
  workspaceId = '',
  specText = '{}',
  notebookCode = '',
  draftVersion,
  canEdit,
  focusCaseId,
  onSaveDraftBeforeRun,
}: {
  appId: string
  workspaceId?: string
  specText?: string
  notebookCode?: string
  draftVersion: number
  canEdit: boolean
  handlerSuggestions?: string[]
  focusCaseId?: string | null
  onSaveDraftBeforeRun: () => Promise<number | null>
}) {
  const qc = useQueryClient()
  const editor = useApplicationEditor(specText, workspaceId, notebookCode)
  const [selectedId, setSelectedId] = useState<string | null>(null)
  const [draft, setDraft] = useState<CaseDraft | null>(null)
  const [dirty, setDirty] = useState(false)
  const [saving, setSaving] = useState(false)
  const [running, setRunning] = useState<'all' | 'one' | null>(null)
  const [err, setErr] = useState('')
  const [delTarget, setDelTarget] = useState<TestCase | null>(null)
  const [pendingNav, setPendingNav] = useState<PendingNav | null>(null)
  const [focusAfterDelete, setFocusAfterDelete] = useState<string | null>(null)
  const [resultsByCase, setResultsByCase] = useState<Record<string, ResultEntry>>({})
  const listRef = useRef<HTMLDivElement>(null)

  const q = useQuery({
    queryKey: ['app-test-cases', appId],
    queryFn: () => api.get<TestCaseListResp>(wsPath(`/api/v1/applications/${encodeURIComponent(appId)}/test-cases`)),
  })

  const cases = useMemo(() => q.data?.test_cases ?? [], [q.data?.test_cases])

  // Sync the server's latest suite run (also written by the publish
  // review dialog and MCP): a result replaces ours when its run is newer.
  useEffect(() => {
    const lr = q.data?.latest_run
    if (!lr?.results?.length) return
    setResultsByCase((prev) => {
      const next = { ...prev }
      for (const r of lr.results) {
        const cur = next[r.case_id]
        if (!cur || newerThan(lr.run_at, cur.runAt)) {
          next[r.case_id] = { result: r, runAt: lr.run_at, version: draftVersion }
        }
      }
      return next
    })
  }, [q.data?.latest_run, draftVersion])

  const openCase = (tc: TestCase) => {
    setSelectedId(tc.id)
    setDraft(toDraft(tc))
    setDirty(false)
    setErr('')
  }

  const startNewNow = () => {
    setSelectedId(null)
    setDraft(emptyDraft())
    setDirty(true)
    setErr('')
  }

  // C2: replacing a dirty draft (incl. an unsaved new case) asks first.
  const navigate = (nav: PendingNav) => {
    if (dirty && draft) {
      setPendingNav(nav)
      return
    }
    if (nav.kind === 'select') openCase(nav.tc)
    else startNewNow()
  }

  // Focus a specific case when jumped from PublishReviewDialog — once per
  // jump, so a later list refetch never replaces the draft being edited.
  const focusedRef = useRef<string | null>(null)
  useEffect(() => {
    if (!focusCaseId) {
      focusedRef.current = null
      return
    }
    if (focusedRef.current === focusCaseId) return
    const found = cases.find((c) => c.id === focusCaseId)
    if (!found) return
    focusedRef.current = focusCaseId
    if (draft?.id === found.id) return
    navigate({ kind: 'select', tc: found })
  }, [focusCaseId, cases]) // eslint-disable-line react-hooks/exhaustive-deps

  // C2: an unsaved draft guards tab close.
  useEffect(() => {
    if (!dirty) return
    const h = (e: BeforeUnloadEvent) => e.preventDefault()
    window.addEventListener('beforeunload', h)
    return () => window.removeEventListener('beforeunload', h)
  }, [dirty])

  // C1: after a delete, focus lands on the neighbouring case in the list.
  // Scheduled after the Confirm unmounts so it wins over its focus return.
  useEffect(() => {
    if (!focusAfterDelete || delTarget) return
    const id = focusAfterDelete
    const t = window.setTimeout(() => {
      const btn = Array.from(listRef.current?.querySelectorAll<HTMLElement>('[data-case-id]') ?? [])
        .find((el) => el.dataset.caseId === id)
      btn?.focus()
      setFocusAfterDelete(null)
    }, 0)
    return () => window.clearTimeout(t)
  }, [focusAfterDelete, delTarget])

  // Auto-select first case when list loads and nothing is selected.
  useEffect(() => {
    if (draft !== null || cases.length === 0) return
    setSelectedId(cases[0].id)
    setDraft(toDraft(cases[0]))
    setDirty(false)
  }, [cases, draft])

  const selectCase = (tc: TestCase) => {
    if (draft?.id === tc.id) return
    navigate({ kind: 'select', tc })
  }

  const startNew = () => navigate({ kind: 'new' })

  const updateDraft = (patch: Partial<CaseDraft>) => {
    setDraft((cur) => (cur ? { ...cur, ...patch } : cur))
    setDirty(true)
    setErr('')
  }

  const saveCurrent = async (): Promise<TestCase | null> => {
    if (!draft) return null
    const verr = validateDraft(draft)
    if (verr) {
      setErr(verr)
      return null
    }
    setSaving(true)
    setErr('')
    try {
      const payload = draftPayload(draft)
      let saved: TestCase
      if (draft.id) {
        const res = await api.put<{ test_case: TestCase }>(
          wsPath(`/api/v1/applications/${encodeURIComponent(appId)}/test-cases/${encodeURIComponent(draft.id)}`),
          payload,
        )
        saved = res.test_case
      } else {
        const res = await api.post<{ test_case: TestCase }>(
          wsPath(`/api/v1/applications/${encodeURIComponent(appId)}/test-cases`),
          payload,
        )
        saved = res.test_case
      }
      setSelectedId(saved.id)
      setDraft(toDraft(saved))
      setDirty(false)
      await qc.invalidateQueries({ queryKey: ['app-test-cases', appId] })
      return saved
    } catch (e) {
      setErr((e as Error).message)
      return null
    } finally {
      setSaving(false)
    }
  }

  const runCases = async (mode: 'all' | 'one') => {
    if (running) return
    setErr('')
    let targetId = selectedId
    if (dirty && draft) {
      const saved = await saveCurrent()
      if (!saved) return
      targetId = saved.id
    }
    if (mode === 'one' && !targetId) return
    setRunning(mode)
    try {
      const latestVer = await onSaveDraftBeforeRun()
      const ver = latestVer ?? draftVersion
      const body: Record<string, unknown> = { version: ver }
      if (mode === 'one' && targetId) body.case_ids = [targetId]
      const suite = await api.post<TestSuiteRun>(
        wsPath(`/api/v1/applications/${encodeURIComponent(appId)}/test-cases/run`),
        body,
      )
      setResultsByCase((prev) => {
        const next = { ...prev }
        for (const r of suite.results) next[r.case_id] = { result: r, runAt: suite.run_at, version: ver }
        return next
      })
      if (mode === 'all') {
        await qc.invalidateQueries({ queryKey: ['app-test-cases', appId] })
      }
    } catch (e) {
      setErr((e as Error).message)
    } finally {
      setRunning(null)
    }
  }

  // F3: a result is stale once the notebook or the case script changed
  // after it ran (saved edits, or unsaved edits in the open draft).
  const staleReason = (tc: TestCase): string | null => {
    const e = resultsByCase[tc.id]
    if (!e) return null
    if (draft?.id === tc.id && dirty) return 'Test script has unsaved changes since this run'
    if (newerThan(tc.updated_at, e.runAt)) return 'Test script changed since this run'
    if (e.version !== draftVersion) return 'Application code changed since this run'
    return null
  }
  const selectedEntity = cases.find((c) => c.id === selectedId) ?? null
  const activeEntry = selectedId ? resultsByCase[selectedId] : undefined
  const activeResult = activeEntry?.result
  const activeStale = selectedEntity ? staleReason(selectedEntity) : null
  const passedCount = cases.filter((c) => resultsByCase[c.id]?.result.status === 'passed').length
  const failedCount = cases.filter((c) => resultsByCase[c.id]?.result.status === 'failed').length
  const staleCount = cases.filter((c) => staleReason(c) !== null).length
  const staleNote = staleCount > 0 ? ` · ${staleCount} stale` : ''

  const onEditorKeyDown = (e: React.KeyboardEvent) => {
    if (!canEdit) return
    if ((e.metaKey || e.ctrlKey) && e.key === 'Enter') {
      e.preventDefault()
      e.stopPropagation()
      void runCases('one')
    } else if ((e.metaKey || e.ctrlKey) && e.key.toLowerCase() === 's') {
      e.preventDefault()
      e.stopPropagation()
      if (dirty && !saving) void saveCurrent()
    }
  }

  return (
    <WorkView>
      {/* Flush workbench toolbar */}
      <div className="wb-toolbar">
        <h3 className="wb-pane-title">Tests</h3>
        <span className="wb-status-num text-sec">{cases.length}</span>
        {failedCount > 0 ? (
          <span className="wb-toolbar-note text-danger">{failedCount} failing · {passedCount} passed{staleNote}</span>
        ) : passedCount > 0 ? (
          <span className="wb-toolbar-note text-live">{passedCount}/{cases.length} passed{staleNote}</span>
        ) : (
          <span className="wb-toolbar-note">Run automatically during Publish</span>
        )}
        <div className="wb-toolbar-side">
          {canEdit && (
            <Button variant="ghost" size="xs" onClick={startNew} data-testid="tc-new">
              <Plus className="mr-1 h-3.5 w-3.5" strokeWidth={1.75} aria-hidden="true" />
              New test case
            </Button>
          )}
          <Button
            variant="primary"
            size="xs"
            disabled={cases.length === 0 || running !== null || !canEdit}
            onClick={() => void runCases('all')}
            data-testid="tc-run-all"
          >
            <Play className="mr-1 h-3 w-3" strokeWidth={2} aria-hidden="true" />
            <SwapLabel show={running === 'all' ? 'Running…' : 'Run all'} options={['Run all', 'Running…']} />
          </Button>
        </div>
      </div>

      {/* Flush two-pane split: left case directory | right Starlark test editor */}
      <div className="wb-pane-split wb-split-stack wb-fill min-h-0">
        <aside className="wb-pane wb-case-list shrink-0" aria-label="Test cases list">
          <div className="wb-pane-body p-1.5">
            {q.isLoading && <div className="p-3"><Loading /></div>}
            {q.isError && <div className="p-2"><Notice tone="warning">Could not load test cases.</Notice></div>}
            {/* Empty list: the editor pane's EmptyState explains it once (no duplicate). */}
            <div className="space-y-0.5" ref={listRef}>
              {cases.map((tc) => {
                const res = resultsByCase[tc.id]?.result
                const stale = staleReason(tc)
                const isSelected = selectedId === tc.id && draft?.id === tc.id
                const statusText = res?.status === 'passed' ? 'Passed' : res?.status === 'failed' ? 'Failed' : 'Not run'
                return (
                  <button
                    key={tc.id}
                    type="button"
                    data-case-id={tc.id}
                    onClick={() => selectCase(tc)}
                    aria-current={isSelected ? 'true' : undefined}
                    className={`flex w-full items-center gap-2 rounded-[3px] px-2.5 py-2 text-left text-xs ${
                      isSelected ? 'bg-accent/10 text-accent' : 'text-ink hover:bg-surface'
                    }`}
                  >
                    {res?.status === 'passed' ? (
                      <CheckCircle2 className={`h-3.5 w-3.5 shrink-0 text-live${stale ? ' opacity-50' : ''}`} strokeWidth={2} aria-hidden="true" />
                    ) : res?.status === 'failed' ? (
                      <XCircle className={`h-3.5 w-3.5 shrink-0 text-danger${stale ? ' opacity-50' : ''}`} strokeWidth={2} aria-hidden="true" />
                    ) : (
                      <Circle className="h-3.5 w-3.5 shrink-0 text-mute" strokeWidth={1.75} aria-hidden="true" />
                    )}
                    <span className="min-w-0 flex-1 truncate font-medium">{tc.name}</span>
                    <span className="sr-only">
                      {`, ${statusText}${stale ? ', stale' : ''}${isSelected && dirty ? ', unsaved changes' : ''}`}
                    </span>
                    {stale && (
                      <span className="shrink-0 font-mono text-[10px] text-mute" title={stale} aria-hidden="true">stale</span>
                    )}
                    {isSelected && dirty && (
                      <span className="shrink-0 font-mono text-[10px] text-warn-text" title="Unsaved changes" aria-hidden="true">●</span>
                    )}
                  </button>
                )
              })}
              {draft && draft.id === null && (
                <div className="flex items-center gap-2 rounded-[3px] bg-accent/10 px-2.5 py-2 text-xs text-accent">
                  <Circle className="h-3.5 w-3.5 shrink-0" strokeWidth={1.75} aria-hidden="true" />
                  <span className="truncate font-medium">{draft.name.trim() || 'Untitled test case'}</span>
                </div>
              )}
            </div>
          </div>
        </aside>

        <section className="wb-pane wb-fill min-w-0">
          <div className="wb-pane-body p-5">
            {!draft ? (
              <EmptyState
                icon={<FlaskConical className="h-5 w-5" strokeWidth={1.5} />}
                title="No test cases yet"
                description="Write Starlark test scripts with test.monkey_patch to mock ext side effects and assert.* to verify behavior before publishing."
                action={canEdit ? <Button variant="primary" size="sm" onClick={startNew}>New test case</Button> : undefined}
              />
            ) : (
              <div className="space-y-4 text-xs">
                {err && <Notice tone="warning">{err}</Notice>}

                {/* Case title & actions */}
                <div className="flex flex-wrap items-start gap-3">
                  <div className="min-w-[220px] flex-1 space-y-1.5">
                    <input
                      aria-label="Test case name"
                      className={`${inputCls} font-medium`}
                      placeholder="Test case name (e.g. Summarizes search with mocked ext)"
                      maxLength={128}
                      disabled={!canEdit}
                      value={draft.name}
                      onChange={(e) => updateDraft({ name: e.target.value })}
                      data-testid="tc-name"
                    />
                    <input
                      aria-label="Test case description"
                      className={inputCls}
                      placeholder="Optional description"
                      maxLength={500}
                      disabled={!canEdit}
                      value={draft.description}
                      onChange={(e) => updateDraft({ description: e.target.value })}
                    />
                  </div>
                  {canEdit && (
                    <div className="flex shrink-0 items-center gap-1.5">
                      <Button
                        size="sm"
                        disabled={running !== null || saving}
                        onClick={() => void runCases('one')}
                        data-testid="tc-run-one"
                      >
                        <Play className="mr-1 h-3 w-3" strokeWidth={2} aria-hidden="true" />
                        <SwapLabel show={running === 'one' ? 'Running…' : 'Run'} options={['Run', 'Running…']} />
                      </Button>
                      <Button
                        variant="primary"
                        size="sm"
                        disabled={!dirty || saving}
                        onClick={() => void saveCurrent()}
                        data-testid="tc-save"
                      >
                        <SwapLabel show={saving ? 'Saving…' : 'Save'} options={['Save', 'Saving…']} />
                      </Button>
                      {selectedEntity && (
                        <Button
                          variant="ghost"
                          size="sm"
                          className="text-sec hover:text-danger"
                          onClick={() => setDelTarget(selectedEntity)}
                          aria-label="Delete test case"
                        >
                          <Trash2 className="h-3.5 w-3.5" strokeWidth={1.75} aria-hidden="true" />
                        </Button>
                      )}
                    </div>
                  )}
                </div>

                {/* Starlark test script editor — the same flush cell as a
                    notebook section (head row, hairline, editor), not a
                    boxed settings card. */}
                <div onKeyDownCapture={onEditorKeyDown}>
                  <header className="nb-card-head">
                    <h3 className="nb-name">Test script (Starlark)</h3>
                    <span className="ml-auto whitespace-nowrap font-mono text-[11px] text-sec">
                      ⌘/Ctrl+Enter run · ⌘/Ctrl+S save
                    </span>
                  </header>
                  <div className="nb-editor" data-testid="tc-code">
                    <CodeMirror
                      value={draft.code}
                      minHeight="220px"
                      maxHeight="480px"
                      editable={canEdit}
                      extensions={editor.extensions}
                      onChange={(code) => updateDraft({ code })}
                      theme={cmTheme}
                    />
                  </div>
                </div>

                {/* Live execution result */}
                {activeResult && (
                  <div className="rounded-[3px] border border-line bg-paper" aria-label="Latest test result">
                    <div className="flex flex-wrap items-center gap-2 border-b border-line bg-surface px-3 py-2">
                      {activeResult.status === 'passed' ? (
                        <CheckCircle2 className="h-4 w-4 shrink-0 text-live" strokeWidth={2} aria-hidden="true" />
                      ) : (
                        <XCircle className="h-4 w-4 shrink-0 text-danger" strokeWidth={2} aria-hidden="true" />
                      )}
                      <span className="font-semibold text-ink">
                        {activeResult.status === 'passed' ? 'Passed' : 'Failed'}
                      </span>
                      {activeResult.error_code && (
                        <span className="rounded-[2px] border border-danger/30 bg-danger/5 px-1.5 py-px font-mono text-[10px] text-danger">
                          {activeResult.error_code}
                        </span>
                      )}
                      <span className="font-mono text-[11px] text-sec tabular-nums">
                        {activeResult.duration_ms}ms · {activeResult.steps} steps
                      </span>
                      {activeStale && (
                        <span className="ml-auto rounded-[2px] border border-warn/40 bg-warn/10 px-1.5 py-px text-[11px] text-warn-text">
                          Stale — {activeStale.charAt(0).toLowerCase() + activeStale.slice(1)}. Run again to refresh.
                        </span>
                      )}
                    </div>

                    {(activeResult.error_message || activeResult.stdout) && (
                      <div className="space-y-2.5 p-3">
                        {activeResult.error_message && (
                          <div className="rounded-[3px] border border-danger/30 bg-danger/5 px-2.5 py-1.5 font-mono text-[11px] text-danger whitespace-pre-wrap">
                            {activeResult.error_message}
                          </div>
                        )}
                        {activeResult.stdout && (
                          <div>
                            <div className="mb-1 font-mono text-[11px] text-sec">Stdout</div>
                            <pre className="max-h-48 overflow-auto rounded-[3px] border border-line bg-code p-2 font-mono text-[11px] text-ink">
                              {activeResult.stdout}
                            </pre>
                          </div>
                        )}
                      </div>
                    )}
                  </div>
                )}
              </div>
            )}
          </div>
        </section>
      </div>

      <WorkStatusbar>
        <span className="wb-grow wb-status-num">
          {cases.length} test case{cases.length === 1 ? '' : 's'}
        </span>
      </WorkStatusbar>

      {delTarget && (
        <Confirm
          tone="danger"
          title={`Delete test case “${delTarget.name}”?`}
          confirm="Delete"
          pending="Deleting…"
          onClose={() => setDelTarget(null)}
          action={async () => {
            await api.del(wsPath(`/api/v1/applications/${encodeURIComponent(appId)}/test-cases/${encodeURIComponent(delTarget.id)}`))
            // Drop the row from the cached list before the refetch lands:
            // the auto-select effect would otherwise still see the stale
            // entry and reopen the case just deleted (a ghost draft when
            // it was the last one).
            qc.setQueryData<TestCaseListResp>(['app-test-cases', appId], (old) =>
              old ? { ...old, test_cases: old.test_cases.filter((c) => c.id !== delTarget.id) } : old)
            const idx = cases.findIndex((c) => c.id === delTarget.id)
            const neighbour = idx < 0 ? null : (cases[idx + 1] ?? cases[idx - 1] ?? null)
            if (neighbour) {
              openCase(neighbour)
              setFocusAfterDelete(neighbour.id)
            } else {
              setSelectedId(null)
              setDraft(null)
              setDirty(false)
            }
            await qc.invalidateQueries({ queryKey: ['app-test-cases', appId] })
          }}
        >
          <p className="text-sm text-body">This removes the saved test case from the application’s release checklist.</p>
        </Confirm>
      )}

      {pendingNav && (
        <Confirm
          tone="danger"
          title="Discard unsaved changes?"
          confirm="Discard"
          pending="Discarding…"
          onClose={() => setPendingNav(null)}
          action={async () => {
            if (pendingNav.kind === 'select') openCase(pendingNav.tc)
            else startNewNow()
          }}
        >
          <p className="text-sm text-body">
            {draft?.id === null
              ? 'The new test case has not been saved and will be lost.'
              : `Unsaved edits to “${draft?.name.trim() || 'this test case'}” will be lost.`}
          </p>
        </Confirm>
      )}
    </WorkView>
  )
}
