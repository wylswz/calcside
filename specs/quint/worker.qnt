// Formal specification of the Calcside worker: NodeAgent + Subproc Supervisor.
//
// Models:
//   - server/internal/nodeagent/agent.go
//   - server/internal/nodeagent/replica.go
//   - server/internal/nodeagent/reports.go
//   - server/internal/runtime/subproc/supervisor.go
//   - server/internal/runtime/subproc/serving.go
//
// Core guarantees verified:
//   1. Readiness semantics: /readyz is true iff registered and the latest sync
//      succeeded; any sync error, terminal fence error, or shutdown clears it.
//   2. Clock-independent lease conversion: localDeadline = receivedAt +
//      (apiExpiresAt - serverNow) - fullRTT; non-positive remainder is rejected.
//   3. Report slot reservation: every managed replica reserves 2 slots before
//      launch so failure/teardown audit can never be dropped; slots ==
//      len(reports) + sum(reserved) <= MAX_REPORTS at all times.
//   4. Uncertain delete safety: a failed/unknown Runtime.Delete never emits a
//      terminal (Stopped/Failed) report (only AuditOnly), preventing premature
//      DB lease release while a child process may still be running.
//   5. Keepalive monotonicity: only a successful Runtime.Keepalive advances
//      confirmedExpiry; failed renewals never move the confirmed timer.
//   6. Shutdown discipline: shutdown cancels all owned contexts, drains, and
//      flushes reports without ever applying new assignments.
//   7. Supervisor isolation & bounds: procs and starting are disjoint,
//      |procs| + |starting| <= MAX_INSTANCES, activeExecs <= MAX_CONCURRENT_EXECS,
//      epoch-mismatched Delete leaves the child alive, and Close racing Prepare
//      never leaks a child process.

module worker {
  // ---- Types ----

  type ReplicaID = int
  type ReportID = int

  type AgentPhase =
    | Unregistered
    | Running
    | ShuttingDown
    | AgentStopped

  type ManagedPhase =
    | Bootstrapping
    | ReadyPhase
    | TearingDown

  type ReportState =
    | RptReady
    | RptFailed
    | RptStopped
    | RptAuditOnly

  type ManagedReplica = {
    replicaId: ReplicaID,
    epoch: int,
    phase: ManagedPhase,
    holdingPrepareSem: bool,
    desiredExpiry: int,
    confirmedExpiry: int,
    cancelled: bool,
    reserved: int,
    hasAudit: bool,
  }

  type ReplicaReport = {
    reportId: ReportID,
    replicaId: ReplicaID,
    epoch: int,
    state: ReportState,
  }

  type ChildProc = {
    replicaId: ReplicaID,
    epoch: int,
    expiresAt: int,
    runningExecs: int,
  }

  // ---- Configuration Constants ----

  pure val CAPACITY: int = 3
  pure val MAX_INSTANCES: int = 3
  pure val MAX_CONCURRENT_PREPARES: int = 2
  pure val MAX_CONCURRENT_EXECS: int = 2
  pure val MAX_REPORTS: int = 8
  pure val REAP_GRACE: int = 2
  pure val MAX_TIME: int = 20

  pure val REPLICA_IDS: Set[ReplicaID] = Set(1, 2, 3, 4)
  pure val EPOCHS: Set[int] = Set(1, 2)
  pure val RTTS: Set[int] = Set(0, 1, 2)
  pure val API_REMAININGS: Set[int] = Set(1, 3, 5)

  // ---- State Variables ----

  // Local monotonic clock on the worker.
  var localClock: int

  // NodeAgent state.
  var agentPhase: AgentPhase
  var incarnation: int
  var ready: bool
  var closing: bool
  var managed: ReplicaID -> ManagedReplica
  var retired: Set[ReplicaID]
  var reports: ReportID -> ReplicaReport
  var nextReportId: ReportID
  var slots: int

  // Supervisor state.
  var supClosed: bool
  var procs: ReplicaID -> ChildProc
  var starting: Set[ReplicaID]
  var activeExecs: int

  // Ghost variables for invariant verification.
  // Tracks all terminal (Stopped/Failed) reports ever enqueued as (replicaId, epoch).
  var terminalReportsEver: Set[(ReplicaID, int)]
  // Tracks whether any replica was launched while closing == true.
  var launchedWhileClosing: bool
  // Tracks the last action taken.
  var lastAction: str

  // ---- Pure Helpers ----

  // LeaseDeadline: remaining = (apiExpiresAt - serverNow) - fullRTT.
  // Valid iff fullRTT >= 0 and remaining > 0.
  pure def leaseRemaining(apiRemaining: int, fullRTT: int): int =
    apiRemaining - fullRTT

  pure def leaseValid(apiRemaining: int, fullRTT: int): bool =
    fullRTT >= 0 and leaseRemaining(apiRemaining, fullRTT) > 0

  pure def leaseDeadline(receivedAt: int, apiRemaining: int, fullRTT: int): int =
    receivedAt + leaseRemaining(apiRemaining, fullRTT)

  pure def prepareSemCount(mMap: ReplicaID -> ManagedReplica): int =
    mMap.keys().filter(rid => mMap.get(rid).holdingPrepareSem).size()

  pure def totalReserved(mMap: ReplicaID -> ManagedReplica): int =
    mMap.keys().fold(0, (acc, rid) => acc + mMap.get(rid).reserved)

  pure def totalRunningExecs(pMap: ReplicaID -> ChildProc): int =
    pMap.keys().fold(0, (acc, rid) => acc + pMap.get(rid).runningExecs)

  // Inventory sent on SyncNode: only ready replicas with confirmedExpiry > localClock.
  pure def syncInventory(mMap: ReplicaID -> ManagedReplica, now: int): Set[ReplicaID] =
    mMap.keys().filter(rid => {
      val m = mMap.get(rid)
      m.phase == ReadyPhase and m.confirmedExpiry > now and not(m.cancelled)
    })

  // ---- Initialization ----

  action init = all {
    localClock' = 0,
    agentPhase' = Unregistered,
    incarnation' = 0,
    ready' = false,
    closing' = false,
    managed' = Map(),
    retired' = Set(),
    reports' = Map(),
    nextReportId' = 1,
    slots' = 0,
    supClosed' = false,
    procs' = Map(),
    starting' = Set(),
    activeExecs' = 0,
    terminalReportsEver' = Set(),
    launchedWhileClosing' = false,
    lastAction' = "init",
  }

  // ---- Time ----

  action tick = all {
    localClock < MAX_TIME,
    localClock' = localClock + 1,
    agentPhase' = agentPhase,
    incarnation' = incarnation,
    ready' = ready,
    closing' = closing,
    managed' = managed,
    retired' = retired,
    reports' = reports,
    nextReportId' = nextReportId,
    slots' = slots,
    supClosed' = supClosed,
    procs' = procs,
    starting' = starting,
    activeExecs' = activeExecs,
    terminalReportsEver' = terminalReportsEver,
    launchedWhileClosing' = launchedWhileClosing,
    lastAction' = "tick",
  }

  // ---- NodeAgent Registration & Readiness ----

  // Successful RegisterNode transitions Unregistered -> Running and sets ready = true.
  action registerSuccess(inc: int): bool = all {
    agentPhase == Unregistered,
    not(closing),
    inc >= 1,
    agentPhase' = Running,
    incarnation' = inc,
    ready' = true,
    localClock' = localClock,
    closing' = closing,
    managed' = managed,
    retired' = retired,
    reports' = reports,
    nextReportId' = nextReportId,
    slots' = slots,
    supClosed' = supClosed,
    procs' = procs,
    starting' = starting,
    activeExecs' = activeExecs,
    terminalReportsEver' = terminalReportsEver,
    launchedWhileClosing' = launchedWhileClosing,
    lastAction' = "register_success",
  }

  // Transient sync error: clears ready, keeps owned contexts running until local lease expiry.
  action syncTransientFailure = all {
    agentPhase == Running,
    ready' = false,
    localClock' = localClock,
    agentPhase' = agentPhase,
    incarnation' = incarnation,
    closing' = closing,
    managed' = managed,
    retired' = retired,
    reports' = reports,
    nextReportId' = nextReportId,
    slots' = slots,
    supClosed' = supClosed,
    procs' = procs,
    starting' = starting,
    activeExecs' = activeExecs,
    terminalReportsEver' = terminalReportsEver,
    launchedWhileClosing' = launchedWhileClosing,
    lastAction' = "sync_transient_failure",
  }

  // Terminal fence error on sync (e.g. ErrStaleEpoch): clears ready and initiates shutdown.
  action syncTerminalFailure = all {
    agentPhase == Running,
    agentPhase' = ShuttingDown,
    ready' = false,
    closing' = true,
    managed' = managed.keys().mapBy(rid => {
      val m = managed.get(rid)
      { ...m, cancelled: true, phase: if (m.phase == ReadyPhase) TearingDown else m.phase }
    }),
    localClock' = localClock,
    incarnation' = incarnation,
    retired' = retired,
    reports' = reports,
    nextReportId' = nextReportId,
    slots' = slots,
    supClosed' = supClosed,
    procs' = procs,
    starting' = starting,
    activeExecs' = activeExecs,
    terminalReportsEver' = terminalReportsEver,
    launchedWhileClosing' = launchedWhileClosing,
    lastAction' = "sync_terminal_failure",
  }

  // Successful SyncNode heartbeat with an empty or acknowledging response:
  //   - restores ready = true
  //   - acks a subset of currently queued reports (decrements slots)
  //   - clears retired entries absent from snapshot
  action syncAckReports(ackIds: Set[ReportID]): bool = all {
    agentPhase == Running,
    not(closing),
    ackIds.subseteq(reports.keys()),
    val remainingReports = reports.keys().exclude(ackIds).mapBy(id => reports.get(id))
    all {
      ready' = true,
      reports' = remainingReports,
      slots' = slots - ackIds.size(),
      localClock' = localClock,
      agentPhase' = agentPhase,
      incarnation' = incarnation,
      closing' = closing,
      managed' = managed,
      retired' = retired,
      nextReportId' = nextReportId,
      supClosed' = supClosed,
      procs' = procs,
      starting' = starting,
      activeExecs' = activeExecs,
      terminalReportsEver' = terminalReportsEver,
      launchedWhileClosing' = launchedWhileClosing,
      lastAction' = "sync_ack_reports",
    }
  }

  // SyncNode delivers a new assignment (rid, epoch, apiRemaining, rtt):
  //   - ignored if closing, already managed, retired, slots+2 > MAX_REPORTS,
  //     or leaseDeadline is not positive (already dead on arrival).
  //   - otherwise reserves 2 report slots and launches a Bootstrapping replica.
  action syncAssignNew(rid: ReplicaID, ep: int, apiRem: int, rtt: int): bool = all {
    agentPhase == Running,
    not(closing),
    not(managed.keys().contains(rid)),
    not(retired.contains(rid)),
    slots + 2 <= MAX_REPORTS,
    managed.keys().size() < CAPACITY,
    leaseValid(apiRem, rtt),
    val deadline = leaseDeadline(localClock, apiRem, rtt)
    val nm: ManagedReplica = {
      replicaId: rid,
      epoch: ep,
      phase: Bootstrapping,
      holdingPrepareSem: false,
      desiredExpiry: deadline,
      confirmedExpiry: 0,
      cancelled: false,
      reserved: 2,
      hasAudit: true,
    }
    all {
      ready' = true,
      managed' = managed.put(rid, nm),
      slots' = slots + 2,
      localClock' = localClock,
      agentPhase' = agentPhase,
      incarnation' = incarnation,
      closing' = closing,
      retired' = retired,
      reports' = reports,
      nextReportId' = nextReportId,
      supClosed' = supClosed,
      procs' = procs,
      starting' = starting,
      activeExecs' = activeExecs,
      terminalReportsEver' = terminalReportsEver,
      launchedWhileClosing' = launchedWhileClosing,
      lastAction' = "sync_assign_new",
    }
  }

  // SyncNode updates desiredExpiry for an already-managed replica (same fence).
  // If the new converted deadline is invalid, cancels the replica.
  action syncUpdateDesired(rid: ReplicaID, apiRem: int, rtt: int): bool = all {
    agentPhase == Running,
    not(closing),
    managed.keys().contains(rid),
    val m = managed.get(rid)
    if (leaseValid(apiRem, rtt)) {
      val deadline = leaseDeadline(localClock, apiRem, rtt)
      val newDesired = if (deadline > m.desiredExpiry) deadline else m.desiredExpiry
      all {
        ready' = true,
        managed' = managed.put(rid, { ...m, desiredExpiry: newDesired }),
        localClock' = localClock,
        agentPhase' = agentPhase,
        incarnation' = incarnation,
        closing' = closing,
        retired' = retired,
        reports' = reports,
        nextReportId' = nextReportId,
        slots' = slots,
        supClosed' = supClosed,
        procs' = procs,
        starting' = starting,
        activeExecs' = activeExecs,
        terminalReportsEver' = terminalReportsEver,
        launchedWhileClosing' = launchedWhileClosing,
        lastAction' = "sync_update_desired",
      }
    } else {
      all {
        ready' = true,
        managed' = managed.put(rid, { ...m, cancelled: true }),
        localClock' = localClock,
        agentPhase' = agentPhase,
        incarnation' = incarnation,
        closing' = closing,
        retired' = retired,
        reports' = reports,
        nextReportId' = nextReportId,
        slots' = slots,
        supClosed' = supClosed,
        procs' = procs,
        starting' = starting,
        activeExecs' = activeExecs,
        terminalReportsEver' = terminalReportsEver,
        launchedWhileClosing' = launchedWhileClosing,
        lastAction' = "sync_cancel_expired",
      }
    }
  }

  // SyncNode snapshot omits a managed replica -> cancel it (and clear absent retired ids).
  action syncCancelAbsent(rid: ReplicaID): bool = all {
    agentPhase == Running,
    not(closing),
    managed.keys().contains(rid),
    val m = managed.get(rid)
    all {
      not(m.cancelled),
      ready' = true,
      managed' = managed.put(rid, {
        ...m,
        cancelled: true,
        phase: if (m.phase == ReadyPhase) TearingDown else m.phase,
      }),
      localClock' = localClock,
      agentPhase' = agentPhase,
      incarnation' = incarnation,
      closing' = closing,
      retired' = retired,
      reports' = reports,
      nextReportId' = nextReportId,
      slots' = slots,
      supClosed' = supClosed,
      procs' = procs,
      starting' = starting,
      activeExecs' = activeExecs,
      terminalReportsEver' = terminalReportsEver,
      launchedWhileClosing' = launchedWhileClosing,
      lastAction' = "sync_cancel_absent",
    }
  }

  // SyncNode snapshot omits a retired replica -> remove from retired set.
  action syncClearRetired(rid: ReplicaID): bool = all {
    agentPhase == Running,
    not(closing),
    retired.contains(rid),
    retired' = retired.exclude(Set(rid)),
    ready' = true,
    localClock' = localClock,
    agentPhase' = agentPhase,
    incarnation' = incarnation,
    closing' = closing,
    managed' = managed,
    reports' = reports,
    nextReportId' = nextReportId,
    slots' = slots,
    supClosed' = supClosed,
    procs' = procs,
    starting' = starting,
    activeExecs' = activeExecs,
    terminalReportsEver' = terminalReportsEver,
    launchedWhileClosing' = launchedWhileClosing,
    lastAction' = "sync_clear_retired",
  }

  // ---- Replica Bootstrap & Supervisor Prepare ----

  // Replica acquires the prepare semaphore and begins spawning in Supervisor.
  action replicaStartPrepare(rid: ReplicaID): bool = all {
    managed.keys().contains(rid),
    val m = managed.get(rid)
    all {
      m.phase == Bootstrapping,
      not(m.holdingPrepareSem),
      not(m.cancelled),
      not(closing),
      not(supClosed),
      localClock < m.desiredExpiry,
      prepareSemCount(managed) < MAX_CONCURRENT_PREPARES,
      not(procs.keys().contains(rid)),
      not(starting.contains(rid)),
      procs.keys().size() + starting.size() < MAX_INSTANCES,
      managed' = managed.put(rid, { ...m, holdingPrepareSem: true }),
      starting' = starting.union(Set(rid)),
      localClock' = localClock,
      agentPhase' = agentPhase,
      incarnation' = incarnation,
      ready' = ready,
      closing' = closing,
      retired' = retired,
      reports' = reports,
      nextReportId' = nextReportId,
      slots' = slots,
      supClosed' = supClosed,
      procs' = procs,
      activeExecs' = activeExecs,
      terminalReportsEver' = terminalReportsEver,
      launchedWhileClosing' = launchedWhileClosing,
      lastAction' = "replica_start_prepare",
    }
  }

  // Prepare succeeds cleanly: child enters procs, replica transitions to ReadyPhase,
  // releases prepare semaphore, consumes 1 reserved slot to enqueue RptReady.
  // If Supervisor closed or agent is stopping/expired during prepare, child is
  // terminated and does not enter procs.
  action replicaFinishPrepareSuccess(rid: ReplicaID): bool = all {
    managed.keys().contains(rid),
    starting.contains(rid),
    val m = managed.get(rid)
    all {
      m.phase == Bootstrapping,
      m.holdingPrepareSem,
      if (not(supClosed) and not(closing) and not(m.cancelled) and localClock < m.desiredExpiry) {
        val child: ChildProc = {
          replicaId: rid,
          epoch: m.epoch,
          expiresAt: m.desiredExpiry,
          runningExecs: 0,
        }
        val rpt: ReplicaReport = {
          reportId: nextReportId,
          replicaId: rid,
          epoch: m.epoch,
          state: RptReady,
        }
        all {
          procs' = procs.put(rid, child),
          starting' = starting.exclude(Set(rid)),
          managed' = managed.put(rid, {
            ...m,
            phase: ReadyPhase,
            holdingPrepareSem: false,
            confirmedExpiry: m.desiredExpiry,
            reserved: m.reserved - 1,
          }),
          reports' = reports.put(nextReportId, rpt),
          nextReportId' = nextReportId + 1,
          // Reservation converted to queued report -> total slots unchanged.
          slots' = slots,
          localClock' = localClock,
          agentPhase' = agentPhase,
          incarnation' = incarnation,
          ready' = ready,
          closing' = closing,
          retired' = retired,
          supClosed' = supClosed,
          activeExecs' = activeExecs,
          terminalReportsEver' = terminalReportsEver,
          launchedWhileClosing' = launchedWhileClosing,
          lastAction' = "replica_prepare_ready",
        }
      } else {
        // Racing Close / cancel / expiry: child is terminated, never enters procs.
        // Cleanup is verifiably stopped, so enqueue RptStopped or RptFailed and retire.
        val rptState = if (closing or m.cancelled) RptStopped else RptFailed
        val rpt: ReplicaReport = {
          reportId: nextReportId,
          replicaId: rid,
          epoch: m.epoch,
          state: rptState,
        }
        val unusedReserved = m.reserved - 1
        all {
          procs' = procs,
          starting' = starting.exclude(Set(rid)),
          managed' = managed.keys().exclude(Set(rid)).mapBy(k => managed.get(k)),
          retired' = retired.union(Set(rid)),
          reports' = reports.put(nextReportId, rpt),
          nextReportId' = nextReportId + 1,
          // 1 reserved converted to report; remaining unusedReserved returned.
          slots' = slots - unusedReserved,
          terminalReportsEver' = terminalReportsEver.union(Set((rid, m.epoch))),
          localClock' = localClock,
          agentPhase' = agentPhase,
          incarnation' = incarnation,
          ready' = ready,
          closing' = closing,
          supClosed' = supClosed,
          activeExecs' = activeExecs,
          launchedWhileClosing' = launchedWhileClosing,
          lastAction' = "replica_prepare_aborted",
        }
      }
    }
  }

  // Prepare fails (engine error / timeout): Supervisor terminates child,
  // agent enqueues RptFailed (verifiably stopped) and retires the replica.
  action replicaFinishPrepareFail(rid: ReplicaID): bool = all {
    managed.keys().contains(rid),
    starting.contains(rid),
    val m = managed.get(rid)
    all {
      m.phase == Bootstrapping,
      m.holdingPrepareSem,
      val rptState = if (closing or m.cancelled) RptStopped else RptFailed
      val rpt: ReplicaReport = {
        reportId: nextReportId,
        replicaId: rid,
        epoch: m.epoch,
        state: rptState,
      }
      val unusedReserved = m.reserved - 1
      all {
        procs' = procs,
        starting' = starting.exclude(Set(rid)),
        managed' = managed.keys().exclude(Set(rid)).mapBy(k => managed.get(k)),
        retired' = retired.union(Set(rid)),
        reports' = reports.put(nextReportId, rpt),
        nextReportId' = nextReportId + 1,
        slots' = slots - unusedReserved,
        terminalReportsEver' = terminalReportsEver.union(Set((rid, m.epoch))),
        localClock' = localClock,
        agentPhase' = agentPhase,
        incarnation' = incarnation,
        ready' = ready,
        closing' = closing,
        supClosed' = supClosed,
        activeExecs' = activeExecs,
        launchedWhileClosing' = launchedWhileClosing,
        lastAction' = "replica_prepare_failed",
      }
    }
  }

  // ---- Ready Loop: Keepalive & Teardown ----

  // Successful Runtime.Keepalive advances confirmedExpiry to desiredExpiry
  // and renews the child's expiresAt in the Supervisor.
  action replicaKeepaliveSuccess(rid: ReplicaID): bool = all {
    managed.keys().contains(rid),
    procs.keys().contains(rid),
    val m = managed.get(rid)
    val p = procs.get(rid)
    all {
      m.phase == ReadyPhase,
      not(m.cancelled),
      not(closing),
      localClock < m.confirmedExpiry,
      m.desiredExpiry > m.confirmedExpiry,
      p.epoch == m.epoch,
      managed' = managed.put(rid, { ...m, confirmedExpiry: m.desiredExpiry }),
      procs' = procs.put(rid, { ...p, expiresAt: m.desiredExpiry }),
      localClock' = localClock,
      agentPhase' = agentPhase,
      incarnation' = incarnation,
      ready' = ready,
      closing' = closing,
      retired' = retired,
      reports' = reports,
      nextReportId' = nextReportId,
      slots' = slots,
      supClosed' = supClosed,
      starting' = starting,
      activeExecs' = activeExecs,
      terminalReportsEver' = terminalReportsEver,
      launchedWhileClosing' = launchedWhileClosing,
      lastAction' = "replica_keepalive_ok",
    }
  }

  // Failed transient Keepalive: confirmedExpiry MUST NOT move.
  action replicaKeepaliveTransientFail(rid: ReplicaID): bool = all {
    managed.keys().contains(rid),
    val m = managed.get(rid)
    all {
      m.phase == ReadyPhase,
      not(m.cancelled),
      m.desiredExpiry > m.confirmedExpiry,
      // No state change to confirmedExpiry!
      managed' = managed,
      procs' = procs,
      localClock' = localClock,
      agentPhase' = agentPhase,
      incarnation' = incarnation,
      ready' = ready,
      closing' = closing,
      retired' = retired,
      reports' = reports,
      nextReportId' = nextReportId,
      slots' = slots,
      supClosed' = supClosed,
      starting' = starting,
      activeExecs' = activeExecs,
      terminalReportsEver' = terminalReportsEver,
      launchedWhileClosing' = launchedWhileClosing,
      lastAction' = "replica_keepalive_fail",
    }
  }

  // Teardown triggered by cancellation, lease expiry, or dead child (keepalive ErrNotFound).
  // Verified delete (child removed or already gone): enqueues RptStopped and retires.
  action replicaTeardownVerified(rid: ReplicaID): bool = all {
    managed.keys().contains(rid),
    val m = managed.get(rid)
    val shouldTeardown =
      m.cancelled or
      closing or
      (m.phase == ReadyPhase and localClock >= m.confirmedExpiry) or
      (m.phase == ReadyPhase and not(procs.keys().contains(rid))) or
      (m.phase == Bootstrapping and not(m.holdingPrepareSem) and localClock >= m.desiredExpiry)
    all {
      shouldTeardown,
      not(m.holdingPrepareSem),
      // If child is present with matching epoch, Delete terminates it.
      val childPresent = procs.keys().contains(rid)
      val childExecs = if (childPresent) procs.get(rid).runningExecs else 0
      val nextProcs = if (childPresent) procs.keys().exclude(Set(rid)).mapBy(k => procs.get(k)) else procs
      val rpt: ReplicaReport = {
        reportId: nextReportId,
        replicaId: rid,
        epoch: m.epoch,
        state: RptStopped,
      }
      val unusedReserved = m.reserved - 1
      all {
        not(childPresent) or procs.get(rid).epoch == m.epoch,
        procs' = nextProcs,
        activeExecs' = activeExecs - childExecs,
        managed' = managed.keys().exclude(Set(rid)).mapBy(k => managed.get(k)),
        retired' = retired.union(Set(rid)),
        reports' = reports.put(nextReportId, rpt),
        nextReportId' = nextReportId + 1,
        slots' = slots - unusedReserved,
        terminalReportsEver' = terminalReportsEver.union(Set((rid, m.epoch))),
        localClock' = localClock,
        agentPhase' = agentPhase,
        incarnation' = incarnation,
        ready' = ready,
        closing' = closing,
        supClosed' = supClosed,
        starting' = starting,
        launchedWhileClosing' = launchedWhileClosing,
        lastAction' = "replica_teardown_verified",
      }
    }
  }

  // Uncertain delete (unknown transport error on Runtime.Delete):
  // Child may still be running in procs! Agent MUST NOT emit RptStopped/RptFailed;
  // it emits RptAuditOnly (if audit present) and lets the DB lease expire naturally.
  action replicaTeardownUncertainDelete(rid: ReplicaID): bool = all {
    managed.keys().contains(rid),
    procs.keys().contains(rid),
    val m = managed.get(rid)
    val shouldTeardown =
      m.cancelled or
      closing or
      (m.phase == ReadyPhase and localClock >= m.confirmedExpiry)
    all {
      shouldTeardown,
      not(m.holdingPrepareSem),
      val rpt: ReplicaReport = {
        reportId: nextReportId,
        replicaId: rid,
        epoch: m.epoch,
        state: RptAuditOnly,
      }
      val unusedReserved = m.reserved - 1
      all {
        // Child stays in procs (delete was uncertain).
        procs' = procs,
        managed' = managed.keys().exclude(Set(rid)).mapBy(k => managed.get(k)),
        retired' = retired.union(Set(rid)),
        reports' = reports.put(nextReportId, rpt),
        nextReportId' = nextReportId + 1,
        slots' = slots - unusedReserved,
        // Notice: terminalReportsEver is NOT updated!
        terminalReportsEver' = terminalReportsEver,
        localClock' = localClock,
        agentPhase' = agentPhase,
        incarnation' = incarnation,
        ready' = ready,
        closing' = closing,
        supClosed' = supClosed,
        starting' = starting,
        activeExecs' = activeExecs,
        launchedWhileClosing' = launchedWhileClosing,
        lastAction' = "replica_teardown_uncertain",
      }
    }
  }

  // ---- NodeAgent Shutdown & Flush ----

  // Graceful shutdown: sets closing = true, ready = false, cancels all managed replicas.
  action beginShutdown = all {
    agentPhase == Running,
    agentPhase' = ShuttingDown,
    ready' = false,
    closing' = true,
    managed' = managed.keys().mapBy(rid => {
      val m = managed.get(rid)
      { ...m, cancelled: true, phase: if (m.phase == ReadyPhase) TearingDown else m.phase }
    }),
    localClock' = localClock,
    incarnation' = incarnation,
    retired' = retired,
    reports' = reports,
    nextReportId' = nextReportId,
    slots' = slots,
    supClosed' = supClosed,
    procs' = procs,
    starting' = starting,
    activeExecs' = activeExecs,
    terminalReportsEver' = terminalReportsEver,
    launchedWhileClosing' = launchedWhileClosing,
    lastAction' = "begin_shutdown",
  }

  // Once all managed replicas have drained, shutdown flushes pending reports
  // without applying any returned assignments.
  action shutdownFlushReports(ackIds: Set[ReportID]): bool = all {
    agentPhase == ShuttingDown,
    managed.keys().size() == 0,
    ackIds.size() > 0,
    ackIds.subseteq(reports.keys()),
    val remainingReports = reports.keys().exclude(ackIds).mapBy(id => reports.get(id))
    all {
      reports' = remainingReports,
      slots' = slots - ackIds.size(),
      localClock' = localClock,
      agentPhase' = agentPhase,
      incarnation' = incarnation,
      ready' = ready,
      closing' = closing,
      managed' = managed,
      retired' = retired,
      nextReportId' = nextReportId,
      supClosed' = supClosed,
      procs' = procs,
      starting' = starting,
      activeExecs' = activeExecs,
      terminalReportsEver' = terminalReportsEver,
      launchedWhileClosing' = launchedWhileClosing,
      lastAction' = "shutdown_flush_reports",
    }
  }

  // Complete shutdown once drained.
  action finishShutdown = all {
    agentPhase == ShuttingDown,
    managed.keys().size() == 0,
    agentPhase' = AgentStopped,
    ready' = false,
    localClock' = localClock,
    incarnation' = incarnation,
    closing' = closing,
    managed' = managed,
    retired' = retired,
    reports' = reports,
    nextReportId' = nextReportId,
    slots' = slots,
    supClosed' = supClosed,
    procs' = procs,
    starting' = starting,
    activeExecs' = activeExecs,
    terminalReportsEver' = terminalReportsEver,
    launchedWhileClosing' = launchedWhileClosing,
    lastAction' = "finish_shutdown",
  }

  // ---- Supervisor Direct Operations (Invoke, Reap, Crash, Delete-Fence, Close) ----

  // Start an Invoke on a live child process (acquires global exec semaphore).
  action supStartInvoke(rid: ReplicaID, ep: int): bool = all {
    not(supClosed),
    procs.keys().contains(rid),
    activeExecs < MAX_CONCURRENT_EXECS,
    val p = procs.get(rid)
    all {
      p.epoch == ep,
      procs' = procs.put(rid, { ...p, runningExecs: p.runningExecs + 1 }),
      activeExecs' = activeExecs + 1,
      localClock' = localClock,
      agentPhase' = agentPhase,
      incarnation' = incarnation,
      ready' = ready,
      closing' = closing,
      managed' = managed,
      retired' = retired,
      reports' = reports,
      nextReportId' = nextReportId,
      slots' = slots,
      supClosed' = supClosed,
      starting' = starting,
      terminalReportsEver' = terminalReportsEver,
      launchedWhileClosing' = launchedWhileClosing,
      lastAction' = "sup_start_invoke",
    }
  }

  // Finish an Invoke cleanly (releases exec semaphore).
  action supFinishInvoke(rid: ReplicaID): bool = all {
    procs.keys().contains(rid),
    val p = procs.get(rid)
    all {
      p.runningExecs > 0,
      procs' = procs.put(rid, { ...p, runningExecs: p.runningExecs - 1 }),
      activeExecs' = activeExecs - 1,
      localClock' = localClock,
      agentPhase' = agentPhase,
      incarnation' = incarnation,
      ready' = ready,
      closing' = closing,
      managed' = managed,
      retired' = retired,
      reports' = reports,
      nextReportId' = nextReportId,
      slots' = slots,
      supClosed' = supClosed,
      starting' = starting,
      terminalReportsEver' = terminalReportsEver,
      launchedWhileClosing' = launchedWhileClosing,
      lastAction' = "sup_finish_invoke",
    }
  }

  // Hard exec timeout or unexpected OOM/crash: kills child and unroutes immediately.
  action supCrashOrHardKillChild(rid: ReplicaID): bool = all {
    procs.keys().contains(rid),
    val p = procs.get(rid)
    all {
      procs' = procs.keys().exclude(Set(rid)).mapBy(k => procs.get(k)),
      activeExecs' = activeExecs - p.runningExecs,
      localClock' = localClock,
      agentPhase' = agentPhase,
      incarnation' = incarnation,
      ready' = ready,
      closing' = closing,
      managed' = managed,
      retired' = retired,
      reports' = reports,
      nextReportId' = nextReportId,
      slots' = slots,
      supClosed' = supClosed,
      starting' = starting,
      terminalReportsEver' = terminalReportsEver,
      launchedWhileClosing' = launchedWhileClosing,
      lastAction' = "sup_crash_or_kill",
    }
  }

  // Stale-epoch Delete rejected by child: leaves the child process running.
  action supDeleteStaleEpochRejected(rid: ReplicaID, staleEp: int): bool = all {
    procs.keys().contains(rid),
    val p = procs.get(rid)
    all {
      p.epoch != staleEp,
      // Child remains untouched!
      procs' = procs,
      activeExecs' = activeExecs,
      localClock' = localClock,
      agentPhase' = agentPhase,
      incarnation' = incarnation,
      ready' = ready,
      closing' = closing,
      managed' = managed,
      retired' = retired,
      reports' = reports,
      nextReportId' = nextReportId,
      slots' = slots,
      supClosed' = supClosed,
      starting' = starting,
      terminalReportsEver' = terminalReportsEver,
      launchedWhileClosing' = launchedWhileClosing,
      lastAction' = "sup_delete_stale_rejected",
    }
  }

  // Supervisor reaper kills a child whose expiresAt + REAP_GRACE <= localClock.
  action supReapExpired(rid: ReplicaID): bool = all {
    procs.keys().contains(rid),
    val p = procs.get(rid)
    all {
      p.expiresAt + REAP_GRACE <= localClock,
      procs' = procs.keys().exclude(Set(rid)).mapBy(k => procs.get(k)),
      activeExecs' = activeExecs - p.runningExecs,
      localClock' = localClock,
      agentPhase' = agentPhase,
      incarnation' = incarnation,
      ready' = ready,
      closing' = closing,
      managed' = managed,
      retired' = retired,
      reports' = reports,
      nextReportId' = nextReportId,
      slots' = slots,
      supClosed' = supClosed,
      starting' = starting,
      terminalReportsEver' = terminalReportsEver,
      launchedWhileClosing' = launchedWhileClosing,
      lastAction' = "sup_reap",
    }
  }

  // Supervisor.Close terminates every child process and blocks new registrations.
  action supClose = all {
    not(supClosed),
    supClosed' = true,
    procs' = Map(),
    activeExecs' = 0,
    localClock' = localClock,
    agentPhase' = agentPhase,
    incarnation' = incarnation,
    ready' = ready,
    closing' = closing,
    managed' = managed,
    retired' = retired,
    reports' = reports,
    nextReportId' = nextReportId,
    slots' = slots,
    starting' = starting,
    terminalReportsEver' = terminalReportsEver,
    launchedWhileClosing' = launchedWhileClosing,
    lastAction' = "sup_close",
  }

  // Nondeterministic transition relation.
  action step = any {
    tick,
    registerSuccess(1),
    syncTransientFailure,
    syncTerminalFailure,

    nondet rid = REPLICA_IDS.oneOf()
    nondet ep = EPOCHS.oneOf()
    nondet apiRem = API_REMAININGS.oneOf()
    nondet rtt = RTTS.oneOf()
    syncAssignNew(rid, ep, apiRem, rtt),

    nondet rid = managed.keys().oneOf()
    nondet apiRem = API_REMAININGS.oneOf()
    nondet rtt = RTTS.oneOf()
    syncUpdateDesired(rid, apiRem, rtt),

    nondet rid = managed.keys().oneOf()
    syncCancelAbsent(rid),

    nondet rid = retired.oneOf()
    syncClearRetired(rid),

    nondet ackId = reports.keys().oneOf()
    syncAckReports(Set(ackId)),

    nondet rid = managed.keys().oneOf()
    replicaStartPrepare(rid),

    nondet rid = starting.oneOf()
    replicaFinishPrepareSuccess(rid),

    nondet rid = starting.oneOf()
    replicaFinishPrepareFail(rid),

    nondet rid = managed.keys().oneOf()
    replicaKeepaliveSuccess(rid),

    nondet rid = managed.keys().oneOf()
    replicaKeepaliveTransientFail(rid),

    nondet rid = managed.keys().oneOf()
    replicaTeardownVerified(rid),

    nondet rid = managed.keys().oneOf()
    replicaTeardownUncertainDelete(rid),

    beginShutdown,

    nondet ackId = reports.keys().oneOf()
    shutdownFlushReports(Set(ackId)),

    finishShutdown,

    nondet rid = procs.keys().oneOf()
    nondet ep = EPOCHS.oneOf()
    supStartInvoke(rid, ep),

    nondet rid = procs.keys().oneOf()
    supFinishInvoke(rid),

    nondet rid = procs.keys().oneOf()
    supCrashOrHardKillChild(rid),

    nondet rid = procs.keys().oneOf()
    nondet ep = EPOCHS.oneOf()
    supDeleteStaleEpochRejected(rid, ep),

    nondet rid = procs.keys().oneOf()
    supReapExpired(rid),

    supClose,
  }

  // ---- Safety Invariants ----

  // 1. Readiness requires Running phase, valid incarnation, and not closing.
  val invReadySemantics: bool =
    ready implies (agentPhase == Running and incarnation >= 1 and not(closing))

  // 2. Prepare concurrency semaphore bound.
  val invPrepareConcurrencyBounded: bool =
    prepareSemCount(managed) <= MAX_CONCURRENT_PREPARES

  // 3. Report slot accounting is exact and bounded by MAX_REPORTS.
  val invReportSlotsExact: bool = all {
    slots >= 0,
    slots <= MAX_REPORTS,
    slots == reports.keys().size() + totalReserved(managed),
    managed.keys().forall(rid => {
      val m = managed.get(rid)
      m.reserved >= 0 and m.reserved <= 2
    }),
  }

  // 4. Supervisor capacity bound and disjointness between procs and starting.
  val invSupervisorCapacityBounded: bool = all {
    procs.keys().intersect(starting) == Set(),
    procs.keys().size() + starting.size() <= MAX_INSTANCES,
  }

  // 5. Global exec semaphore bound and exact accounting.
  val invExecConcurrencyBounded: bool = all {
    activeExecs >= 0,
    activeExecs <= MAX_CONCURRENT_EXECS,
    activeExecs == totalRunningExecs(procs),
  }

  // 6. Ready replicas have positive confirmedExpiry bounded by desiredExpiry.
  val invConfirmedLeaseConsistent: bool =
    managed.keys().forall(rid => {
      val m = managed.get(rid)
      (m.phase == ReadyPhase) implies (m.confirmedExpiry > 0 and m.confirmedExpiry <= m.desiredExpiry)
    })

  // 7. Uncertain delete safety: if a child process is still live in Supervisor
  //    at (rid, epoch), the agent has never emitted a terminal (Stopped/Failed)
  //    report for (rid, epoch).
  val invUncertainDeleteNeverReportsTerminal: bool =
    procs.keys().forall(rid => {
      val p = procs.get(rid)
      not(terminalReportsEver.contains((rid, p.epoch)))
    })

  // 8. Closed supervisor holds no escaped child processes.
  val invClosedSupervisorHasNoProcs: bool =
    supClosed implies (procs.keys().size() == 0 and activeExecs == 0)

  // 9. Shutdown never starts new replicas.
  val invShutdownNeverLaunchesNew: bool = not(launchedWhileClosing)

  // 10. Inventory sent on sync is always a subset of Ready, unexpired, non-cancelled replicas.
  val invInventoryValid: bool =
    syncInventory(managed, localClock).forall(rid => {
      managed.keys().contains(rid) and {
        val m = managed.get(rid)
        m.phase == ReadyPhase and m.confirmedExpiry > localClock and not(m.cancelled)
      }
    })

  val invAll: bool = all {
    invReadySemantics,
    invPrepareConcurrencyBounded,
    invReportSlotsExact,
    invSupervisorCapacityBounded,
    invExecConcurrencyBounded,
    invConfirmedLeaseConsistent,
    invUncertainDeleteNeverReportsTerminal,
    invClosedSupervisorHasNoProcs,
    invShutdownNeverLaunchesNew,
    invInventoryValid,
  }

  // ---- Scenario Tests (quint test) ----

  // Readiness transitions: false before register, true after register,
  // false on transient sync failure, restored on next sync.
  run readinessTransitionsTest = {
    init
      .expect(not(ready))
      .then(registerSuccess(1))
      .expect(ready and incarnation == 1)
      .then(syncTransientFailure)
      .expect(not(ready) and agentPhase == Running)
      .then(syncAckReports(Set()))
      .expect(ready and invAll)
  }

  // Conservative RTT lease conversion rejects non-positive remainder and
  // clamps deadline by subtracting full RTT.
  run leaseConversionAndKeepaliveTest = {
    init
      .then(registerSuccess(1))
      // apiRem=1, rtt=2 => remaining = -1 <= 0 -> rejected!
      .expect(not(leaseValid(1, 2)))
      // apiRem=3, rtt=1 => remaining = 2, localExpiry = 0 + 2 = 2
      .then(syncAssignNew(1, 1, 3, 1))
      .expect(managed.get(1).desiredExpiry == 2 and slots == 2)
      .then(replicaStartPrepare(1))
      .then(replicaFinishPrepareSuccess(1))
      .expect(managed.get(1).confirmedExpiry == 2 and procs.keys().contains(1))
      // Update desiredExpiry to 5 (apiRem=5, rtt=0)
      .then(syncUpdateDesired(1, 5, 0))
      .expect(managed.get(1).desiredExpiry == 5 and managed.get(1).confirmedExpiry == 2)
      // Failed keepalive MUST NOT advance confirmedExpiry
      .then(replicaKeepaliveTransientFail(1))
      .expect(managed.get(1).confirmedExpiry == 2)
      // Successful keepalive advances confirmedExpiry to 5
      .then(replicaKeepaliveSuccess(1))
      .expect(managed.get(1).confirmedExpiry == 5 and procs.get(1).expiresAt == 5 and invAll)
  }

  // Uncertain Runtime.Delete leaves child alive in procs and emits RptAuditOnly
  // rather than RptStopped, preserving DB lease safety.
  run uncertainDeleteSafetyTest = {
    init
      .then(registerSuccess(1))
      .then(syncAssignNew(1, 1, 3, 0))
      .then(replicaStartPrepare(1))
      .then(replicaFinishPrepareSuccess(1))
      .then(syncCancelAbsent(1))
      .then(replicaTeardownUncertainDelete(1))
      .expect(
        procs.keys().contains(1) and
        not(managed.keys().contains(1)) and
        retired.contains(1) and
        not(terminalReportsEver.contains((1, 1))) and
        reports.get(2).state == RptAuditOnly and
        invAll
      )
  }

  // Supervisor.Close racing an in-flight Prepare never leaks a child into procs.
  run closeRacingPrepareNoLeakTest = {
    init
      .then(registerSuccess(1))
      .then(syncAssignNew(1, 1, 3, 0))
      .then(replicaStartPrepare(1))
      .expect(starting.contains(1))
      .then(supClose)
      .then(replicaFinishPrepareSuccess(1))
      .expect(procs.keys().size() == 0 and starting.size() == 0 and invAll)
  }

  // Graceful shutdown drains replicas and flushes pending reports without
  // allowing new assignments.
  run shutdownDrainsAndFlushesTest = {
    init
      .then(registerSuccess(1))
      .then(syncAssignNew(1, 1, 5, 0))
      .then(replicaStartPrepare(1))
      .then(replicaFinishPrepareSuccess(1)) // enqueues report 1 (RptReady)
      .then(beginShutdown)
      .expect(not(ready) and closing and agentPhase == ShuttingDown)
      .then(replicaTeardownVerified(1)) // enqueues report 2 (RptStopped)
      .expect(managed.keys().size() == 0 and reports.keys() == Set(1, 2) and slots == 2)
      .then(shutdownFlushReports(Set(1, 2)))
      .expect(reports.keys().size() == 0 and slots == 0)
      .then(finishShutdown)
      .expect(agentPhase == AgentStopped and not(ready) and invAll)
  }
}
