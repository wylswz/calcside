import { useEffect, useMemo, useState } from 'react'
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
  const [resultsByCase, setResultsByCase] = useState<Record<string, TestCaseResult>>({})

  const q = useQuery({
    queryKey: ['app-test-cases', appId],
    queryFn: () => api.get<TestCaseListResp>(wsPath(`/api/v1/applications/${encodeURIComponent(appId)}/test-cases`)),
  })

  const cases = useMemo(() => q.data?.test_cases ?? [], [q.data?.test_cases])

  // Seed latest candidate results from server when available.
  useEffect(() => {
    const lr = q.data?.latest_run
    if (!lr?.results?.length) return
    setResultsByCase((prev) => {
      const next = { ...prev }
      for (const r of lr.results) {
        if (!next[r.case_id]) next[r.case_id] = r
      }
      return next
    })
  }, [q.data?.latest_run])

  // Focus a specific case when jumped from PublishReviewDialog.
  useEffect(() => {
    if (!focusCaseId) return
    const found = cases.find((c) => c.id === focusCaseId)
    if (found) {
      setSelectedId(found.id)
      setDraft(toDraft(found))
      setDirty(false)
      setErr('')
    }
  }, [focusCaseId, cases])

  // Auto-select first case when list loads and nothing is selected.
  useEffect(() => {
    if (draft !== null || cases.length === 0) return
    setSelectedId(cases[0].id)
    setDraft(toDraft(cases[0]))
    setDirty(false)
  }, [cases, draft])

  const selectCase = (tc: TestCase) => {
    setSelectedId(tc.id)
    setDraft(toDraft(tc))
    setDirty(false)
    setErr('')
  }

  const startNew = () => {
    setSelectedId(null)
    setDraft(emptyDraft())
    setDirty(true)
    setErr('')
  }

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
        for (const r of suite.results) next[r.case_id] = r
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

  const activeResult = selectedId ? resultsByCase[selectedId] : undefined
  const passedCount = cases.filter((c) => resultsByCase[c.id]?.status === 'passed').length
  const failedCount = cases.filter((c) => resultsByCase[c.id]?.status === 'failed').length
  const selectedEntity = cases.find((c) => c.id === selectedId) ?? null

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
          <span className="wb-toolbar-note text-danger">{failedCount} failing · {passedCount} passed</span>
        ) : passedCount > 0 ? (
          <span className="wb-toolbar-note text-live">{passedCount}/{cases.length} passed</span>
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
      <div className="wb-pane-split wb-fill min-h-0">
        <aside className="wb-pane shrink-0" style={{ flex: '0 0 260px' }} aria-label="Test cases list">
          <div className="wb-pane-body p-1.5">
            {q.isLoading && <div className="p-3"><Loading /></div>}
            {q.isError && <div className="p-2"><Notice tone="warning">Could not load test cases.</Notice></div>}
            {!q.isLoading && !q.isError && cases.length === 0 && !draft && (
              <div className="p-3 text-xs text-sec">
                No test cases yet. Write Starlark tests using <code>test.monkey_patch</code> and <code>assert.*</code>.
              </div>
            )}
            <div className="space-y-0.5">
              {cases.map((tc) => {
                const res = resultsByCase[tc.id]
                const isSelected = selectedId === tc.id && draft?.id === tc.id
                return (
                  <button
                    key={tc.id}
                    type="button"
                    onClick={() => selectCase(tc)}
                    className={`flex w-full items-center gap-2 rounded-[3px] px-2.5 py-2 text-left text-xs ${
                      isSelected ? 'bg-accent/10 text-accent' : 'text-ink hover:bg-surface'
                    }`}
                  >
                    {res?.status === 'passed' ? (
                      <CheckCircle2 className="h-3.5 w-3.5 shrink-0 text-live" strokeWidth={2} aria-hidden="true" />
                    ) : res?.status === 'failed' ? (
                      <XCircle className="h-3.5 w-3.5 shrink-0 text-danger" strokeWidth={2} aria-hidden="true" />
                    ) : (
                      <Circle className="h-3.5 w-3.5 shrink-0 text-mute" strokeWidth={1.75} aria-hidden="true" />
                    )}
                    <span className="min-w-0 flex-1 truncate font-medium">{tc.name}</span>
                    {isSelected && dirty && (
                      <span className="shrink-0 font-mono text-[10px] text-warn-text" title="Unsaved changes">●</span>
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
              <div className="mx-auto max-w-3xl space-y-4 text-xs">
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

                {/* Starlark test script editor */}
                <div className="overflow-hidden rounded-[3px] border border-line bg-paper" onKeyDownCapture={onEditorKeyDown}>
                  <div className="flex flex-wrap items-center justify-between gap-2 border-b border-line bg-surface px-3 py-1.5">
                    <span className="font-mono font-medium text-ink">Test script (Starlark)</span>
                    <span className="font-mono text-[11px] text-sec">
                      ⌘/Ctrl+Enter run · ⌘/Ctrl+S save
                    </span>
                  </div>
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
            setSelectedId(null)
            setDraft(null)
            setDirty(false)
            await qc.invalidateQueries({ queryKey: ['app-test-cases', appId] })
          }}
        >
          <p className="text-sm text-body">This removes the saved test case from the application’s release checklist.</p>
        </Confirm>
      )}
    </WorkView>
  )
}
