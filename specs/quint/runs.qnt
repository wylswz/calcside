// Formal specification of Calcside durable application runs & interrupt/resume (EP-0016).
//
// Models:
//   - server/cmd/calcside/internal/service/run/run.go
//   - server/cmd/calcside/internal/service/run/dispatch.go
//
// Core guarantees verified:
//   1. Release pinning: every handler step runs against the release pinned at
//      Begin, even when the application publishes a newer live release mid-run.
//   2. Step chain limit: a waiting step that reaches MAX_STEPS fails with
//      chain_limit instead of queuing another interrupt.
//   3. Terminal immutability: once a run reaches Succeeded/Failed/Unknown/Cancelled,
//      its status and step count never change.
//   4. No transparent retry after dispatch: transport/timeout failure or stale
//      dispatch recovery after a handler step started records Unknown rather
//      than silently replaying a side-effecting step.
//   5. Pre-execution deferral safety: transport/capacity failure during Prepare
//      (before code runs) defers the dispatch with backoff without advancing steps.
//   6. Single active dispatch: at most one interrupt per run is Dispatched at once.

module runs {
  // ---- Types ----

  type RunID = int
  type InterruptID = int
  type ReleaseID = str

  type RunStatus =
    | RunRunning
    | RunWaiting
    | RunSucceeded
    | RunFailed
    | RunUnknown
    | RunCancelled

  type StepStatus =
    | StepRunning
    | StepWaiting
    | StepSucceeded
    | StepFailed
    | StepUnknown

  type InterruptStatus =
    | IntWaiting
    | IntResolved
    | IntExpired
    | IntDispatched
    | IntCompleted
    | IntCancelled

  type RunRecord = {
    id: RunID,
    pinnedRelease: ReleaseID,
    status: RunStatus,
    steps: int,
    activeStepSeq: int,
    activeStepStatus: StepStatus,
  }

  type InterruptRecord = {
    id: InterruptID,
    runId: RunID,
    stepSeq: int,
    status: InterruptStatus,
    expiresAt: int,
    claimUntil: int,       // -1 when unclaimed
    retryAfter: int,       // -1 when not deferred
    dispatchAttempts: int,
    handlerStarted: bool,  // true once StartHandlerStep committed
    resumeKeyActive: bool,
  }

  // ---- Constants ----

  pure val RELEASES: Set[ReleaseID] = Set("rel1", "rel2")
  pure val MAX_STEPS: int = 3
  pure val MAX_RUNS: int = 3
  pure val CLAIM_FOR: int = 3
  pure val DEFAULT_EXPIRE: int = 4
  pure val MAX_TIME: int = 20

  // ---- State Variables ----

  var clock: int
  // Current live release of the application (can advance while runs are waiting).
  var appLiveRelease: ReleaseID
  var runMap: RunID -> RunRecord
  var intMap: InterruptID -> InterruptRecord
  var nextRunId: RunID
  var nextIntId: InterruptID

  // Ghost state for safety invariants.
  var terminalRuns: RunID -> RunRecord
  var executedStepReleases: Set[(RunID, int, ReleaseID)]
  var completedStepKeys: Set[(RunID, int)]
  var lastAction: str

  // ---- Pure Helpers ----

  pure def isTerminalRun(s: RunStatus): bool =
    s == RunSucceeded or s == RunFailed or s == RunUnknown or s == RunCancelled

  pure def isActiveInterrupt(s: InterruptStatus): bool =
    s == IntWaiting or s == IntResolved or s == IntExpired or s == IntDispatched

  pure def backoff(attempts: int): int =
    if (attempts <= 0) 1 else if (attempts == 1) 2 else 4

  // ---- Initialization ----

  action init = all {
    clock' = 0,
    appLiveRelease' = "rel1",
    runMap' = Map(),
    intMap' = Map(),
    nextRunId' = 1,
    nextIntId' = 1,
    terminalRuns' = Map(),
    executedStepReleases' = Set(),
    completedStepKeys' = Set(),
    lastAction' = "init",
  }

  // ---- Actions ----

  action tick = all {
    clock < MAX_TIME,
    clock' = clock + 1,
    appLiveRelease' = appLiveRelease,
    runMap' = runMap,
    intMap' = intMap,
    nextRunId' = nextRunId,
    nextIntId' = nextIntId,
    terminalRuns' = terminalRuns,
    executedStepReleases' = executedStepReleases,
    completedStepKeys' = completedStepKeys,
    lastAction' = "tick",
  }

  // Application publishes a new release (must not affect existing pinned runs).
  action publishAppRelease(rel: ReleaseID): bool = all {
    rel != appLiveRelease,
    appLiveRelease' = rel,
    clock' = clock,
    runMap' = runMap,
    intMap' = intMap,
    nextRunId' = nextRunId,
    nextIntId' = nextIntId,
    terminalRuns' = terminalRuns,
    executedStepReleases' = executedStepReleases,
    completedStepKeys' = completedStepKeys,
    lastAction' = "publish_app_release",
  }

  // Begin a new run pinned to the current appLiveRelease, starting step 0.
  action beginRun = all {
    nextRunId <= MAX_RUNS,
    val rid = nextRunId
    val rec: RunRecord = {
      id: rid,
      pinnedRelease: appLiveRelease,
      status: RunRunning,
      steps: 1,
      activeStepSeq: 0,
      activeStepStatus: StepRunning,
    }
    all {
      runMap' = runMap.put(rid, rec),
      nextRunId' = rid + 1,
      executedStepReleases' = executedStepReleases.union(Set((rid, 0, appLiveRelease))),
      clock' = clock,
      appLiveRelease' = appLiveRelease,
      intMap' = intMap,
      nextIntId' = nextIntId,
      terminalRuns' = terminalRuns,
      completedStepKeys' = completedStepKeys,
      lastAction' = "begin_run",
    }
  }

  // Complete a running step with a terminal outcome (Succeeded, Failed, or Unknown).
  // Any dispatched interrupt that triggered this step is marked Completed.
  action completeStepTerminal(rid: RunID, st: StepStatus): bool = all {
    st == StepSucceeded or st == StepFailed or st == StepUnknown,
    runMap.keys().contains(rid),
    val r = runMap.get(rid)
    all {
      r.status == RunRunning,
      r.activeStepStatus == StepRunning,
      not(completedStepKeys.contains((rid, r.activeStepSeq))),
      val nextStatus =
        if (st == StepSucceeded) RunSucceeded
        else if (st == StepFailed) RunFailed
        else RunUnknown
      val updatedRun = { ...r, status: nextStatus, activeStepStatus: st }
      val updatedInts = intMap.keys().mapBy(iid => {
        val it = intMap.get(iid)
        if (it.runId == rid and it.status == IntDispatched)
          { ...it, status: IntCompleted, claimUntil: -1 }
        else it
      })
      all {
        runMap' = runMap.put(rid, updatedRun),
        intMap' = updatedInts,
        terminalRuns' = terminalRuns.put(rid, updatedRun),
        completedStepKeys' = completedStepKeys.union(Set((rid, r.activeStepSeq))),
        clock' = clock,
        appLiveRelease' = appLiveRelease,
        nextRunId' = nextRunId,
        nextIntId' = nextIntId,
        executedStepReleases' = executedStepReleases,
        lastAction' = "complete_step_terminal",
      }
    }
  }

  // Complete a running step with Waiting: commits a reserved interrupt slot.
  // If steps >= MAX_STEPS, fails the run with chain_limit instead.
  action completeStepWaiting(rid: RunID): bool = all {
    runMap.keys().contains(rid),
    val r = runMap.get(rid)
    all {
      r.status == RunRunning,
      r.activeStepStatus == StepRunning,
      not(completedStepKeys.contains((rid, r.activeStepSeq))),
      if (r.steps >= MAX_STEPS) {
        val failedRun = { ...r, status: RunFailed, activeStepStatus: StepFailed }
        val updatedInts = intMap.keys().mapBy(iid => {
          val it = intMap.get(iid)
          if (it.runId == rid and it.status == IntDispatched)
            { ...it, status: IntCompleted, claimUntil: -1 }
          else it
        })
        all {
          runMap' = runMap.put(rid, failedRun),
          intMap' = updatedInts,
          terminalRuns' = terminalRuns.put(rid, failedRun),
          completedStepKeys' = completedStepKeys.union(Set((rid, r.activeStepSeq))),
          clock' = clock,
          appLiveRelease' = appLiveRelease,
          nextRunId' = nextRunId,
          nextIntId' = nextIntId,
          executedStepReleases' = executedStepReleases,
          lastAction' = "complete_step_chain_limit",
        }
      } else {
        val iid = nextIntId
        val newInt: InterruptRecord = {
          id: iid,
          runId: rid,
          stepSeq: r.activeStepSeq,
          status: IntWaiting,
          expiresAt: clock + DEFAULT_EXPIRE,
          claimUntil: -1,
          retryAfter: -1,
          dispatchAttempts: 0,
          handlerStarted: false,
          resumeKeyActive: true,
        }
        val clearedInts = intMap.keys().mapBy(k => {
          val it = intMap.get(k)
          if (it.runId == rid and it.status == IntDispatched)
            { ...it, status: IntCompleted, claimUntil: -1 }
          else it
        })
        val waitingRun = { ...r, status: RunWaiting, activeStepStatus: StepWaiting }
        all {
          runMap' = runMap.put(rid, waitingRun),
          intMap' = clearedInts.put(iid, newInt),
          nextIntId' = iid + 1,
          completedStepKeys' = completedStepKeys.union(Set((rid, r.activeStepSeq))),
          clock' = clock,
          appLiveRelease' = appLiveRelease,
          nextRunId' = nextRunId,
          terminalRuns' = terminalRuns,
          executedStepReleases' = executedStepReleases,
          lastAction' = "complete_step_waiting",
        }
      }
    }
  }

  // External caller resolves a Waiting interrupt (revokes its bound resume key).
  action resolveInterrupt(iid: InterruptID): bool = all {
    intMap.keys().contains(iid),
    val it = intMap.get(iid)
    val r = runMap.get(it.runId)
    all {
      it.status == IntWaiting,
      r.status == RunWaiting,
      intMap' = intMap.put(iid, { ...it, status: IntResolved, resumeKeyActive: false }),
      clock' = clock,
      appLiveRelease' = appLiveRelease,
      runMap' = runMap,
      nextRunId' = nextRunId,
      nextIntId' = nextIntId,
      terminalRuns' = terminalRuns,
      executedStepReleases' = executedStepReleases,
      completedStepKeys' = completedStepKeys,
      lastAction' = "resolve_interrupt",
    }
  }

  // Dispatcher expires a due Waiting interrupt (clock >= expiresAt).
  action expireInterrupt(iid: InterruptID): bool = all {
    intMap.keys().contains(iid),
    val it = intMap.get(iid)
    val r = runMap.get(it.runId)
    all {
      it.status == IntWaiting,
      r.status == RunWaiting,
      clock >= it.expiresAt,
      intMap' = intMap.put(iid, { ...it, status: IntExpired, resumeKeyActive: false }),
      clock' = clock,
      appLiveRelease' = appLiveRelease,
      runMap' = runMap,
      nextRunId' = nextRunId,
      nextIntId' = nextIntId,
      terminalRuns' = terminalRuns,
      executedStepReleases' = executedStepReleases,
      completedStepKeys' = completedStepKeys,
      lastAction' = "expire_interrupt",
    }
  }

  // Dispatcher claims a Resolved or Expired interrupt via CAS.
  action claimDispatch(iid: InterruptID): bool = all {
    intMap.keys().contains(iid),
    val it = intMap.get(iid)
    val r = runMap.get(it.runId)
    all {
      it.status == IntResolved or it.status == IntExpired,
      r.status == RunWaiting,
      it.retryAfter == -1 or clock >= it.retryAfter,
      // At most one dispatched interrupt per run.
      not(intMap.keys().exists(k => intMap.get(k).runId == it.runId and intMap.get(k).status == IntDispatched)),
      intMap' = intMap.put(iid, {
        ...it,
        status: IntDispatched,
        claimUntil: clock + CLAIM_FOR,
        dispatchAttempts: it.dispatchAttempts + 1,
      }),
      clock' = clock,
      appLiveRelease' = appLiveRelease,
      runMap' = runMap,
      nextRunId' = nextRunId,
      nextIntId' = nextIntId,
      terminalRuns' = terminalRuns,
      executedStepReleases' = executedStepReleases,
      completedStepKeys' = completedStepKeys,
      lastAction' = "claim_dispatch",
    }
  }

  // Pre-execution failure (e.g. worker Prepare transport/capacity error before
  // StartHandlerStep): defers the dispatch with backoff without starting a step.
  action deferDispatchPreExec(iid: InterruptID): bool = all {
    intMap.keys().contains(iid),
    val it = intMap.get(iid)
    all {
      it.status == IntDispatched,
      not(it.handlerStarted),
      intMap' = intMap.put(iid, {
        ...it,
        status: IntResolved,
        claimUntil: -1,
        retryAfter: clock + backoff(it.dispatchAttempts),
      }),
      clock' = clock,
      appLiveRelease' = appLiveRelease,
      runMap' = runMap,
      nextRunId' = nextRunId,
      nextIntId' = nextIntId,
      terminalRuns' = terminalRuns,
      executedStepReleases' = executedStepReleases,
      completedStepKeys' = completedStepKeys,
      lastAction' = "defer_dispatch",
    }
  }

  // StartHandlerStep: transitions Dispatched interrupt into a new running step
  // on the run's pinnedRelease (never appLiveRelease).
  action startHandlerStep(iid: InterruptID): bool = all {
    intMap.keys().contains(iid),
    val it = intMap.get(iid)
    val r = runMap.get(it.runId)
    all {
      it.status == IntDispatched,
      not(it.handlerStarted),
      r.status == RunWaiting,
      clock < it.claimUntil,
      val nextSeq = r.steps
      val updatedRun = {
        ...r,
        status: RunRunning,
        steps: r.steps + 1,
        activeStepSeq: nextSeq,
        activeStepStatus: StepRunning,
      }
      all {
        runMap' = runMap.put(r.id, updatedRun),
        intMap' = intMap.put(iid, { ...it, handlerStarted: true }),
        executedStepReleases' = executedStepReleases.union(Set((r.id, nextSeq, r.pinnedRelease))),
        clock' = clock,
        appLiveRelease' = appLiveRelease,
        nextRunId' = nextRunId,
        nextIntId' = nextIntId,
        terminalRuns' = terminalRuns,
        completedStepKeys' = completedStepKeys,
        lastAction' = "start_handler_step",
      }
    }
  }

  // RecoverStaleDispatch: claim lease expired (clock >= claimUntil).
  // If handlerStarted == true, the worker may have executed side effects ->
  // mark step & run Unknown (NEVER silently replay!).
  // If handlerStarted == false, no user code ran -> return to Resolved for retry.
  action recoverStaleDispatch(iid: InterruptID): bool = all {
    intMap.keys().contains(iid),
    val it = intMap.get(iid)
    val r = runMap.get(it.runId)
    all {
      it.status == IntDispatched,
      clock >= it.claimUntil,
      if (it.handlerStarted) {
        val unknownRun = { ...r, status: RunUnknown, activeStepStatus: StepUnknown }
        all {
          runMap' = runMap.put(r.id, unknownRun),
          intMap' = intMap.put(iid, { ...it, status: IntCompleted, claimUntil: -1 }),
          terminalRuns' = terminalRuns.put(r.id, unknownRun),
          completedStepKeys' = completedStepKeys.union(Set((r.id, r.activeStepSeq))),
          clock' = clock,
          appLiveRelease' = appLiveRelease,
          nextRunId' = nextRunId,
          nextIntId' = nextIntId,
          executedStepReleases' = executedStepReleases,
          lastAction' = "recover_stale_unknown",
        }
      } else {
        all {
          runMap' = runMap,
          intMap' = intMap.put(iid, { ...it, status: IntResolved, claimUntil: -1 }),
          terminalRuns' = terminalRuns,
          completedStepKeys' = completedStepKeys,
          clock' = clock,
          appLiveRelease' = appLiveRelease,
          nextRunId' = nextRunId,
          nextIntId' = nextIntId,
          executedStepReleases' = executedStepReleases,
          lastAction' = "recover_stale_requeue",
        }
      }
    }
  }

  // Cancel a non-terminal run and all its active interrupts.
  action cancelRun(rid: RunID): bool = all {
    runMap.keys().contains(rid),
    val r = runMap.get(rid)
    all {
      not(isTerminalRun(r.status)),
      val cancelledRun = { ...r, status: RunCancelled }
      val updatedInts = intMap.keys().mapBy(iid => {
        val it = intMap.get(iid)
        if (it.runId == rid and isActiveInterrupt(it.status))
          { ...it, status: IntCancelled, claimUntil: -1, resumeKeyActive: false }
        else it
      })
      all {
        runMap' = runMap.put(rid, cancelledRun),
        intMap' = updatedInts,
        terminalRuns' = terminalRuns.put(rid, cancelledRun),
        clock' = clock,
        appLiveRelease' = appLiveRelease,
        nextRunId' = nextRunId,
        nextIntId' = nextIntId,
        executedStepReleases' = executedStepReleases,
        completedStepKeys' = completedStepKeys,
        lastAction' = "cancel_run",
      }
    }
  }

  action step = any {
    tick,
    nondet rel = RELEASES.oneOf()
    publishAppRelease(rel),
    beginRun,
    nondet rid = runMap.keys().oneOf()
    nondet st = Set(StepSucceeded, StepFailed, StepUnknown).oneOf()
    completeStepTerminal(rid, st),
    nondet rid = runMap.keys().oneOf()
    completeStepWaiting(rid),
    nondet iid = intMap.keys().oneOf()
    resolveInterrupt(iid),
    nondet iid = intMap.keys().oneOf()
    expireInterrupt(iid),
    nondet iid = intMap.keys().oneOf()
    claimDispatch(iid),
    nondet iid = intMap.keys().oneOf()
    deferDispatchPreExec(iid),
    nondet iid = intMap.keys().oneOf()
    startHandlerStep(iid),
    nondet iid = intMap.keys().oneOf()
    recoverStaleDispatch(iid),
    nondet rid = runMap.keys().oneOf()
    cancelRun(rid),
  }

  // ---- Safety Invariants ----

  // 1. Every step ever executed for a run used that run's pinnedRelease.
  val invPinnedReleaseImmutable: bool =
    executedStepReleases.forall(entry => {
      val rid = entry._1
      val rel = entry._3
      runMap.keys().contains(rid) and runMap.get(rid).pinnedRelease == rel
    })

  // 2. Step chain limit is never exceeded.
  val invStepBudgetRespected: bool =
    runMap.keys().forall(rid => {
      val r = runMap.get(rid)
      r.steps >= 1 and r.steps <= MAX_STEPS
    })

  // 3. Terminal runs never mutate (status, steps, activeStepSeq are frozen).
  val invTerminalRunsImmutable: bool =
    terminalRuns.keys().forall(rid =>
      runMap.keys().contains(rid) and runMap.get(rid) == terminalRuns.get(rid)
    )

  // 4. Every RunWaiting run has at least one active interrupt.
  val invWaitingRunHasActiveInterrupt: bool =
    runMap.keys().forall(rid =>
      (runMap.get(rid).status == RunWaiting) implies
        intMap.keys().exists(iid =>
          intMap.get(iid).runId == rid and isActiveInterrupt(intMap.get(iid).status)
        )
    )

  // 5. At most one interrupt per run is Dispatched at any time.
  val invAtMostOneDispatchedPerRun: bool =
    intMap.keys().forall(i1 =>
      intMap.keys().forall(i2 => {
        val a = intMap.get(i1)
        val b = intMap.get(i2)
        (i1 != i2 and a.runId == b.runId and a.status == IntDispatched and b.status == IntDispatched)
          implies false
      })
    )

  // 6. Bound resume keys are active only while the interrupt is Waiting.
  val invResumeKeyScopedToWaiting: bool =
    intMap.keys().forall(iid => {
      val it = intMap.get(iid)
      it.resumeKeyActive implies (it.status == IntWaiting)
    })

  val invAll: bool = all {
    invPinnedReleaseImmutable,
    invStepBudgetRespected,
    invTerminalRunsImmutable,
    invWaitingRunHasActiveInterrupt,
    invAtMostOneDispatchedPerRun,
    invResumeKeyScopedToWaiting,
  }

  // ---- Scenario Tests ----

  // Waiting run resumes against its pinned release even after a new release publishes.
  run pinnedReleaseAcrossInterruptTest = {
    init
      .then(beginRun) // rid=1 pinned to rel1
      .then(completeStepWaiting(1)) // iid=1 Waiting
      .then(publishAppRelease("rel2")) // app moves to rel2
      .then(resolveInterrupt(1))
      .then(claimDispatch(1))
      .then(startHandlerStep(1)) // step 1 must still execute rel1
      .expect(executedStepReleases.contains((1, 1, "rel1")) and not(executedStepReleases.contains((1, 1, "rel2"))))
      .then(completeStepTerminal(1, StepSucceeded))
      .expect(runMap.get(1).status == RunSucceeded and invAll)
  }

  // Stale dispatch recovery after handler started marks the run Unknown instead of replaying.
  run staleDispatchAfterStartMarksUnknownTest = {
    init
      .then(beginRun)
      .then(completeStepWaiting(1))
      .then(resolveInterrupt(1))
      .then(claimDispatch(1)) // claimUntil = 3
      .then(startHandlerStep(1))
      .then(tick)
      .then(tick)
      .then(tick) // clock=3 >= claimUntil
      .then(recoverStaleDispatch(1))
      .expect(runMap.get(1).status == RunUnknown and intMap.get(1).status == IntCompleted and invAll)
  }

  // Chain limit: waiting on step MAX_STEPS fails the run instead of creating another interrupt.
  run chainLimitEnforcedTest = {
    init
      .then(beginRun) // step 1
      .then(completeStepWaiting(1))
      .then(resolveInterrupt(1))
      .then(claimDispatch(1))
      .then(startHandlerStep(1)) // step 2
      .then(completeStepWaiting(1))
      .then(resolveInterrupt(2))
      .then(claimDispatch(2))
      .then(startHandlerStep(2)) // step 3 == MAX_STEPS
      .then(completeStepWaiting(1)) // must fail with chain_limit
      .expect(runMap.get(1).status == RunFailed and runMap.get(1).steps == MAX_STEPS and invAll)
  }
}
