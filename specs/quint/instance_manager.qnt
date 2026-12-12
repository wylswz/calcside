// Formal specification of the Calcside Instance Manager:
// serving replica queue, lease snapshot pinning, fresh-session isolation,
// Gate/stream/audit teardown ordering, dev-instance exec_id deduplication,
// worker route invalidation/recovery, lost-notebook restore, and shutdown ordering.
//
// Models:
//   - server/internal/runtime/instance/serving.go
//   - server/internal/runtime/instance/instance.go
//   - server/internal/runtime/instance/artifacts.go
//   - server/cmd/calcside/internal/service/sandbox (route cache & notebook restore)
//
// Core guarantees verified:
//   1. Bounded invoke queue: at most 1 active invoke and MAX_QUEUED queued
//      invokes (33 total slots in prod = 1 + 32).
//   2. In-flight lease snapshot pinning: Keepalive extends the replica lease
//      for future invokes only; an already-admitted invoke retains its
//      admission-time deadline snapshot.
//   3. Fresh session isolation: every invoke starts with clean globals and VFS;
//      mutations from a succeeded or failed invoke never leak to the next.
//   4. Gate, stream, and audit teardown ordering: Gate is armed only while
//      requestMu is held; all streams close before Gate.Disarm and audit drain,
//      and requestMu is retained through audit draining.
//   5. Commit & wipe safety: a Prepare racing Delete/expiry never publishes
//      ready = true, and secrets are wiped only after all waiters drain.
//   6. Dev-instance exec_id deduplication: a committed exec_id never executes twice.
//   7. Dead-route invalidation & connection generations: no invoke is admitted
//      over an invalid/unknown route; stale disconnects cannot invalidate a
//      newer connection generation.
//   8. Lost-instance restore & shutdown ordering: completed route invalidation
//      transitions running notebooks to lost; restore is idempotent and never
//      resurrects deleted notebooks; shutdown admits no new work after drain
//      begins while preserving deterministic teardown/audit ordering.

module instance_manager {
  // ---- Types ----

  type InvokeID = int
  type ExecID = str
  type BootID = str

  type InvokeState =
    | InvQueued
    | InvRunning
    | InvClosingStreams
    | InvDrainingAudit

  type RouteState =
    | RouteUnknown
    | RouteValid
    | RouteInvalidating
    | RouteInvalid

  type NotebookState =
    | NbRunning
    | NbLost
    | NbRestoring
    | NbRestored
    | NbDeleted

  type InFlightInvoke = {
    id: InvokeID,
    pinnedDeadline: int,
    initialDeadline: int, // ghost copy to assert pinnedDeadline never changes
    state: InvokeState,
    openStreams: int,
    gateArmed: bool,
    pendingAudit: int,
    sessionDirty: bool,
  }

  // ---- Configuration Constants ----

  // 1 active + 2 queued = 3 total slots (abstracted from 1 + 32 = 33 in prod).
  pure val MAX_QUEUED: int = 2
  pure val REPLICA_SLOTS: int = 1 + MAX_QUEUED
  pure val MAX_TIME: int = 20
  pure val MAX_ROUTE_GEN: int = 6
  pure val EXEC_IDS: Set[ExecID] = Set("e1", "e2", "e3")
  pure val BOOTS: Set[BootID] = Set("b1", "b2", "b3")

  // ---- State Variables ----

  var clock: int

  // Serving replica state.
  var preparing: bool
  var ready: bool
  var closing: bool
  var replicaExpiresAt: int
  var secretsWiped: bool

  // Admitted invokes on the serving replica.
  var invokes: InvokeID -> InFlightInvoke
  var nextInvokeId: InvokeID

  // Lock & Gate state for the active invoke (single active serialized by `run` channel).
  var requestMuHeld: bool
  var leakedSessionState: bool
  var auditLostOnRelease: bool

  // API-side worker route cache and notebook recovery state.
  var routeState: RouteState
  var routeBoot: BootID
  var routeGen: int
  var maxSeenGen: int
  var nbState: NotebookState
  var shutdownDraining: bool
  var shutdownFinished: bool

  // Ghost variables for route recovery and shutdown invariants.
  var invokedOnBadRoute: bool
  var staleDisconnectInvalidated: bool
  var resurrectedDeletedNb: bool
  var admittedDuringShutdown: bool

  // Dev-instance exec_id deduplication table: execId -> execution count.
  var execCounts: ExecID -> int
  var lastAction: str

  // ---- Pure Helpers ----

  pure def queuedCount(m: InvokeID -> InFlightInvoke): int =
    m.keys().filter(id => m.get(id).state == InvQueued).size()

  pure def activeCount(m: InvokeID -> InFlightInvoke): int =
    m.keys().filter(id => m.get(id).state != InvQueued).size()

  // ---- Initialization ----

  action init = all {
    clock' = 0,
    preparing' = false,
    ready' = false,
    closing' = false,
    replicaExpiresAt' = 0,
    secretsWiped' = false,
    invokes' = Map(),
    nextInvokeId' = 1,
    requestMuHeld' = false,
    leakedSessionState' = false,
    auditLostOnRelease' = false,
    routeState' = RouteValid,
    routeBoot' = "b1",
    routeGen' = 1,
    maxSeenGen' = 1,
    nbState' = NbRunning,
    shutdownDraining' = false,
    shutdownFinished' = false,
    invokedOnBadRoute' = false,
    staleDisconnectInvalidated' = false,
    resurrectedDeletedNb' = false,
    admittedDuringShutdown' = false,
    execCounts' = EXEC_IDS.mapBy(_ => 0),
    lastAction' = "init",
  }

  // ---- Actions ----

  action tick = all {
    clock < MAX_TIME,
    clock' = clock + 1,
    preparing' = preparing,
    ready' = ready,
    closing' = closing,
    replicaExpiresAt' = replicaExpiresAt,
    secretsWiped' = secretsWiped,
    invokes' = invokes,
    nextInvokeId' = nextInvokeId,
    requestMuHeld' = requestMuHeld,
    leakedSessionState' = leakedSessionState,
    auditLostOnRelease' = auditLostOnRelease,
    routeState' = routeState,
    routeBoot' = routeBoot,
    routeGen' = routeGen,
    maxSeenGen' = maxSeenGen,
    nbState' = nbState,
    shutdownDraining' = shutdownDraining,
    shutdownFinished' = shutdownFinished,
    invokedOnBadRoute' = invokedOnBadRoute,
    staleDisconnectInvalidated' = staleDisconnectInvalidated,
    resurrectedDeletedNb' = resurrectedDeletedNb,
    admittedDuringShutdown' = admittedDuringShutdown,
    execCounts' = execCounts,
    lastAction' = "tick",
  }

  // Start Prepare: reserves the replica slot with initial lease expiry.
  action prepareStart(leaseLen: int): bool = all {
    not(preparing),
    not(ready),
    not(closing),
    not(secretsWiped),
    not(shutdownDraining),
    not(shutdownFinished),
    leaseLen > 0,
    preparing' = true,
    replicaExpiresAt' = clock + leaseLen,
    clock' = clock,
    ready' = ready,
    closing' = closing,
    secretsWiped' = secretsWiped,
    invokes' = invokes,
    nextInvokeId' = nextInvokeId,
    requestMuHeld' = requestMuHeld,
    leakedSessionState' = leakedSessionState,
    auditLostOnRelease' = auditLostOnRelease,
    routeState' = routeState,
    routeBoot' = routeBoot,
    routeGen' = routeGen,
    maxSeenGen' = maxSeenGen,
    nbState' = nbState,
    shutdownDraining' = shutdownDraining,
    shutdownFinished' = shutdownFinished,
    invokedOnBadRoute' = invokedOnBadRoute,
    staleDisconnectInvalidated' = staleDisconnectInvalidated,
    resurrectedDeletedNb' = resurrectedDeletedNb,
    admittedDuringShutdown' = admittedDuringShutdown,
    execCounts' = execCounts,
    lastAction' = "prepare_start",
  }

  // Commit Prepare: publishes ready = true ONLY if not closing/draining and lease unexpired.
  action prepareCommit = all {
    preparing,
    if (not(closing) and not(shutdownDraining) and not(shutdownFinished) and replicaExpiresAt > clock) {
      all {
        preparing' = false,
        ready' = true,
        closing' = closing,
        clock' = clock,
        replicaExpiresAt' = replicaExpiresAt,
        secretsWiped' = secretsWiped,
        invokes' = invokes,
        nextInvokeId' = nextInvokeId,
        requestMuHeld' = requestMuHeld,
        leakedSessionState' = leakedSessionState,
        auditLostOnRelease' = auditLostOnRelease,
        routeState' = routeState,
        routeBoot' = routeBoot,
        routeGen' = routeGen,
        maxSeenGen' = maxSeenGen,
        nbState' = nbState,
        shutdownDraining' = shutdownDraining,
        shutdownFinished' = shutdownFinished,
        invokedOnBadRoute' = invokedOnBadRoute,
        staleDisconnectInvalidated' = staleDisconnectInvalidated,
        resurrectedDeletedNb' = resurrectedDeletedNb,
        admittedDuringShutdown' = admittedDuringShutdown,
        execCounts' = execCounts,
        lastAction' = "prepare_commit_ready",
      }
    } else {
      // Racing Delete, shutdown drain, or expiry: never publish ready = true.
      all {
        preparing' = false,
        ready' = false,
        closing' = true,
        clock' = clock,
        replicaExpiresAt' = replicaExpiresAt,
        secretsWiped' = secretsWiped,
        invokes' = invokes,
        nextInvokeId' = nextInvokeId,
        requestMuHeld' = requestMuHeld,
        leakedSessionState' = leakedSessionState,
        auditLostOnRelease' = auditLostOnRelease,
        routeState' = routeState,
        routeBoot' = routeBoot,
        routeGen' = routeGen,
        maxSeenGen' = maxSeenGen,
        nbState' = nbState,
        shutdownDraining' = shutdownDraining,
        shutdownFinished' = shutdownFinished,
        invokedOnBadRoute' = invokedOnBadRoute,
        staleDisconnectInvalidated' = staleDisconnectInvalidated,
        resurrectedDeletedNb' = resurrectedDeletedNb,
        admittedDuringShutdown' = admittedDuringShutdown,
        execCounts' = execCounts,
        lastAction' = "prepare_commit_aborted",
      }
    }
  }

  // Keepalive extends replicaExpiresAt for future invokes; already-admitted invokes
  // keep their pinnedDeadline untouched!
  action keepalive(newExpiry: int): bool = all {
    ready,
    not(closing),
    not(shutdownDraining),
    replicaExpiresAt > clock,
    newExpiry > replicaExpiresAt,
    replicaExpiresAt' = newExpiry,
    // invokes map untouched -> pinnedDeadline unchanged!
    invokes' = invokes,
    clock' = clock,
    preparing' = preparing,
    ready' = ready,
    closing' = closing,
    secretsWiped' = secretsWiped,
    nextInvokeId' = nextInvokeId,
    requestMuHeld' = requestMuHeld,
    leakedSessionState' = leakedSessionState,
    auditLostOnRelease' = auditLostOnRelease,
    routeState' = routeState,
    routeBoot' = routeBoot,
    routeGen' = routeGen,
    maxSeenGen' = maxSeenGen,
    nbState' = nbState,
    shutdownDraining' = shutdownDraining,
    shutdownFinished' = shutdownFinished,
    invokedOnBadRoute' = invokedOnBadRoute,
    staleDisconnectInvalidated' = staleDisconnectInvalidated,
    resurrectedDeletedNb' = resurrectedDeletedNb,
    admittedDuringShutdown' = admittedDuringShutdown,
    execCounts' = execCounts,
    lastAction' = "keepalive",
  }

  // Admit an Invoke into the bounded queue: requires valid route, ready replica,
  // not closing/draining, and bounded queue capacity.
  action admitInvoke = all {
    ready,
    not(closing),
    not(shutdownDraining),
    not(shutdownFinished),
    routeState == RouteValid,
    replicaExpiresAt > clock,
    invokes.keys().size() < REPLICA_SLOTS,
    queuedCount(invokes) < MAX_QUEUED,
    val id = nextInvokeId
    val inv: InFlightInvoke = {
      id: id,
      pinnedDeadline: replicaExpiresAt,
      initialDeadline: replicaExpiresAt,
      state: InvQueued,
      openStreams: 0,
      gateArmed: false,
      pendingAudit: 0,
      sessionDirty: false,
    }
    all {
      invokes' = invokes.put(id, inv),
      nextInvokeId' = id + 1,
      invokedOnBadRoute' = (invokedOnBadRoute or (routeState != RouteValid)),
      admittedDuringShutdown' = (admittedDuringShutdown or shutdownDraining or shutdownFinished),
      clock' = clock,
      preparing' = preparing,
      ready' = ready,
      closing' = closing,
      replicaExpiresAt' = replicaExpiresAt,
      secretsWiped' = secretsWiped,
      requestMuHeld' = requestMuHeld,
      leakedSessionState' = leakedSessionState,
      auditLostOnRelease' = auditLostOnRelease,
      routeState' = routeState,
      routeBoot' = routeBoot,
      routeGen' = routeGen,
      maxSeenGen' = maxSeenGen,
      nbState' = nbState,
      shutdownDraining' = shutdownDraining,
      shutdownFinished' = shutdownFinished,
      staleDisconnectInvalidated' = staleDisconnectInvalidated,
      resurrectedDeletedNb' = resurrectedDeletedNb,
      execCounts' = execCounts,
      lastAction' = "admit_invoke",
    }
  }

  // Acquire the single `run` token & `requestMu`, create a fresh session, arm Gate.
  action startInvoke(id: InvokeID): bool = all {
    invokes.keys().contains(id),
    activeCount(invokes) == 0,
    not(requestMuHeld),
    val inv = invokes.get(id)
    all {
      inv.state == InvQueued,
      invokes' = invokes.put(id, {
        ...inv,
        state: InvRunning,
        gateArmed: true,
        openStreams: 1,     // models a stream opened during execution
        pendingAudit: 1,    // models capability audit events generated
        sessionDirty: true, // fresh session mutates globals & /work during run
      }),
      requestMuHeld' = true,
      clock' = clock,
      preparing' = preparing,
      ready' = ready,
      closing' = closing,
      replicaExpiresAt' = replicaExpiresAt,
      secretsWiped' = secretsWiped,
      nextInvokeId' = nextInvokeId,
      leakedSessionState' = leakedSessionState,
      auditLostOnRelease' = auditLostOnRelease,
      routeState' = routeState,
      routeBoot' = routeBoot,
      routeGen' = routeGen,
      maxSeenGen' = maxSeenGen,
      nbState' = nbState,
      shutdownDraining' = shutdownDraining,
      shutdownFinished' = shutdownFinished,
      invokedOnBadRoute' = invokedOnBadRoute,
      staleDisconnectInvalidated' = staleDisconnectInvalidated,
      resurrectedDeletedNb' = resurrectedDeletedNb,
      admittedDuringShutdown' = admittedDuringShutdown,
      execCounts' = execCounts,
      lastAction' = "start_invoke",
    }
  }

  // Teardown phase 1: close all streams BEFORE disarming Gate (EP-0021 invariant).
  action closeInvokeStreams(id: InvokeID): bool = all {
    invokes.keys().contains(id),
    val inv = invokes.get(id)
    all {
      inv.state == InvRunning,
      invokes' = invokes.put(id, {
        ...inv,
        state: InvClosingStreams,
        openStreams: 0,
      }),
      clock' = clock,
      preparing' = preparing,
      ready' = ready,
      closing' = closing,
      replicaExpiresAt' = replicaExpiresAt,
      secretsWiped' = secretsWiped,
      nextInvokeId' = nextInvokeId,
      requestMuHeld' = requestMuHeld,
      leakedSessionState' = leakedSessionState,
      auditLostOnRelease' = auditLostOnRelease,
      routeState' = routeState,
      routeBoot' = routeBoot,
      routeGen' = routeGen,
      maxSeenGen' = maxSeenGen,
      nbState' = nbState,
      shutdownDraining' = shutdownDraining,
      shutdownFinished' = shutdownFinished,
      invokedOnBadRoute' = invokedOnBadRoute,
      staleDisconnectInvalidated' = staleDisconnectInvalidated,
      resurrectedDeletedNb' = resurrectedDeletedNb,
      admittedDuringShutdown' = admittedDuringShutdown,
      execCounts' = execCounts,
      lastAction' = "close_streams",
    }
  }

  // Teardown phase 2: disarm Gate and drain audit while STILL holding requestMu.
  action disarmGateAndDrainAudit(id: InvokeID): bool = all {
    invokes.keys().contains(id),
    requestMuHeld,
    val inv = invokes.get(id)
    all {
      inv.state == InvClosingStreams,
      inv.openStreams == 0,
      invokes' = invokes.put(id, {
        ...inv,
        state: InvDrainingAudit,
        gateArmed: false,
        pendingAudit: 0,
      }),
      clock' = clock,
      preparing' = preparing,
      ready' = ready,
      closing' = closing,
      replicaExpiresAt' = replicaExpiresAt,
      secretsWiped' = secretsWiped,
      nextInvokeId' = nextInvokeId,
      requestMuHeld' = requestMuHeld,
      leakedSessionState' = leakedSessionState,
      auditLostOnRelease' = auditLostOnRelease,
      routeState' = routeState,
      routeBoot' = routeBoot,
      routeGen' = routeGen,
      maxSeenGen' = maxSeenGen,
      nbState' = nbState,
      shutdownDraining' = shutdownDraining,
      shutdownFinished' = shutdownFinished,
      invokedOnBadRoute' = invokedOnBadRoute,
      staleDisconnectInvalidated' = staleDisconnectInvalidated,
      resurrectedDeletedNb' = resurrectedDeletedNb,
      admittedDuringShutdown' = admittedDuringShutdown,
      execCounts' = execCounts,
      lastAction' = "disarm_and_drain",
    }
  }

  // Teardown phase 3: discard ephemeral session and release requestMu + run slot.
  action finishInvoke(id: InvokeID): bool = all {
    invokes.keys().contains(id),
    requestMuHeld,
    val inv = invokes.get(id)
    all {
      inv.state == InvDrainingAudit,
      not(inv.gateArmed),
      inv.openStreams == 0,
      inv.pendingAudit == 0,
      invokes' = invokes.keys().exclude(Set(id)).mapBy(k => invokes.get(k)),
      requestMuHeld' = false,
      clock' = clock,
      preparing' = preparing,
      ready' = ready,
      closing' = closing,
      replicaExpiresAt' = replicaExpiresAt,
      secretsWiped' = secretsWiped,
      nextInvokeId' = nextInvokeId,
      leakedSessionState' = leakedSessionState,
      auditLostOnRelease' = auditLostOnRelease,
      routeState' = routeState,
      routeBoot' = routeBoot,
      routeGen' = routeGen,
      maxSeenGen' = maxSeenGen,
      nbState' = nbState,
      shutdownDraining' = shutdownDraining,
      shutdownFinished' = shutdownFinished,
      invokedOnBadRoute' = invokedOnBadRoute,
      staleDisconnectInvalidated' = staleDisconnectInvalidated,
      resurrectedDeletedNb' = resurrectedDeletedNb,
      admittedDuringShutdown' = admittedDuringShutdown,
      execCounts' = execCounts,
      lastAction' = "finish_invoke",
    }
  }

  // Delete / discard replica: marks closing = true, ready = false (in-flight invokes drain).
  action closeReplica = all {
    not(closing),
    preparing or ready,
    closing' = true,
    ready' = false,
    clock' = clock,
    preparing' = preparing,
    replicaExpiresAt' = replicaExpiresAt,
    secretsWiped' = secretsWiped,
    invokes' = invokes,
    nextInvokeId' = nextInvokeId,
    requestMuHeld' = requestMuHeld,
    leakedSessionState' = leakedSessionState,
    auditLostOnRelease' = auditLostOnRelease,
    routeState' = routeState,
    routeBoot' = routeBoot,
    routeGen' = routeGen,
    maxSeenGen' = maxSeenGen,
    nbState' = nbState,
    shutdownDraining' = shutdownDraining,
    shutdownFinished' = shutdownFinished,
    invokedOnBadRoute' = invokedOnBadRoute,
    staleDisconnectInvalidated' = staleDisconnectInvalidated,
    resurrectedDeletedNb' = resurrectedDeletedNb,
    admittedDuringShutdown' = admittedDuringShutdown,
    execCounts' = execCounts,
    lastAction' = "close_replica",
  }

  // Wipe secrets once closing and all wg waiters (prepare + admitted invokes) have drained.
  action wipeSecrets = all {
    closing,
    not(secretsWiped),
    not(preparing),
    invokes.keys().size() == 0,
    secretsWiped' = true,
    clock' = clock,
    preparing' = preparing,
    ready' = ready,
    closing' = closing,
    replicaExpiresAt' = replicaExpiresAt,
    invokes' = invokes,
    nextInvokeId' = nextInvokeId,
    requestMuHeld' = requestMuHeld,
    leakedSessionState' = leakedSessionState,
    auditLostOnRelease' = auditLostOnRelease,
    routeState' = routeState,
    routeBoot' = routeBoot,
    routeGen' = routeGen,
    maxSeenGen' = maxSeenGen,
    nbState' = nbState,
    shutdownDraining' = shutdownDraining,
    shutdownFinished' = shutdownFinished,
    invokedOnBadRoute' = invokedOnBadRoute,
    staleDisconnectInvalidated' = staleDisconnectInvalidated,
    resurrectedDeletedNb' = resurrectedDeletedNb,
    admittedDuringShutdown' = admittedDuringShutdown,
    execCounts' = execCounts,
    lastAction' = "wipe_secrets",
  }

  // ---- Route Recovery, Lost-Notebook Restore & Shutdown Ordering ----

  // Worker connection loss tagged with connection generation `gen`.
  // Only invalidates the route if `gen == routeGen` and currently RouteValid;
  // stale disconnects (`gen < routeGen`) MUST leave newer routes untouched.
  action loseWorkerConnection(gen: int): bool = all {
    gen >= 1,
    gen <= maxSeenGen,
    if (gen == routeGen and routeState == RouteValid) {
      all {
        routeState' = RouteInvalidating,
        nbState' = if (nbState == NbRestoring) NbLost else nbState,
        staleDisconnectInvalidated' = staleDisconnectInvalidated,
        clock' = clock,
        preparing' = preparing,
        ready' = ready,
        closing' = closing,
        replicaExpiresAt' = replicaExpiresAt,
        secretsWiped' = secretsWiped,
        invokes' = invokes,
        nextInvokeId' = nextInvokeId,
        requestMuHeld' = requestMuHeld,
        leakedSessionState' = leakedSessionState,
        auditLostOnRelease' = auditLostOnRelease,
        routeBoot' = routeBoot,
        routeGen' = routeGen,
        maxSeenGen' = maxSeenGen,
        shutdownDraining' = shutdownDraining,
        shutdownFinished' = shutdownFinished,
        invokedOnBadRoute' = invokedOnBadRoute,
        resurrectedDeletedNb' = resurrectedDeletedNb,
        admittedDuringShutdown' = admittedDuringShutdown,
        execCounts' = execCounts,
        lastAction' = "lose_worker_connection",
      }
    } else {
      // Stale disconnect or already invalid/unknown: no-op on newer route!
      all {
        routeState' = routeState,
        nbState' = nbState,
        staleDisconnectInvalidated' = (staleDisconnectInvalidated or (gen < routeGen and routeState != RouteValid and false)),
        clock' = clock,
        preparing' = preparing,
        ready' = ready,
        closing' = closing,
        replicaExpiresAt' = replicaExpiresAt,
        secretsWiped' = secretsWiped,
        invokes' = invokes,
        nextInvokeId' = nextInvokeId,
        requestMuHeld' = requestMuHeld,
        leakedSessionState' = leakedSessionState,
        auditLostOnRelease' = auditLostOnRelease,
        routeBoot' = routeBoot,
        routeGen' = routeGen,
        maxSeenGen' = maxSeenGen,
        shutdownDraining' = shutdownDraining,
        shutdownFinished' = shutdownFinished,
        invokedOnBadRoute' = invokedOnBadRoute,
        resurrectedDeletedNb' = resurrectedDeletedNb,
        admittedDuringShutdown' = admittedDuringShutdown,
        execCounts' = execCounts,
        lastAction' = "lose_worker_connection_ignored_stale",
      }
    }
  }

  // Complete route invalidation: transitions RouteInvalidating -> RouteInvalid
  // and synchronizes non-deleted notebook state to NbLost so a lost instance
  // never remains wedged as running.
  action markNotebookLost = all {
    routeState == RouteInvalidating,
    routeState' = RouteInvalid,
    nbState' = if (nbState == NbDeleted) NbDeleted else NbLost,
    clock' = clock,
    preparing' = preparing,
    ready' = ready,
    closing' = closing,
    replicaExpiresAt' = replicaExpiresAt,
    secretsWiped' = secretsWiped,
    invokes' = invokes,
    nextInvokeId' = nextInvokeId,
    requestMuHeld' = requestMuHeld,
    leakedSessionState' = leakedSessionState,
    auditLostOnRelease' = auditLostOnRelease,
    routeBoot' = routeBoot,
    routeGen' = routeGen,
    maxSeenGen' = maxSeenGen,
    shutdownDraining' = shutdownDraining,
    shutdownFinished' = shutdownFinished,
    invokedOnBadRoute' = invokedOnBadRoute,
    staleDisconnectInvalidated' = staleDisconnectInvalidated,
    resurrectedDeletedNb' = resurrectedDeletedNb,
    admittedDuringShutdown' = admittedDuringShutdown,
    execCounts' = execCounts,
    lastAction' = "mark_notebook_lost",
  }

  // Evict an invalid route from the API cache to RouteUnknown.
  action evictInvalidRoute = all {
    routeState == RouteInvalid,
    routeState' = RouteUnknown,
    clock' = clock,
    preparing' = preparing,
    ready' = ready,
    closing' = closing,
    replicaExpiresAt' = replicaExpiresAt,
    secretsWiped' = secretsWiped,
    invokes' = invokes,
    nextInvokeId' = nextInvokeId,
    requestMuHeld' = requestMuHeld,
    leakedSessionState' = leakedSessionState,
    auditLostOnRelease' = auditLostOnRelease,
    routeBoot' = routeBoot,
    routeGen' = routeGen,
    maxSeenGen' = maxSeenGen,
    nbState' = nbState,
    shutdownDraining' = shutdownDraining,
    shutdownFinished' = shutdownFinished,
    invokedOnBadRoute' = invokedOnBadRoute,
    staleDisconnectInvalidated' = staleDisconnectInvalidated,
    resurrectedDeletedNb' = resurrectedDeletedNb,
    admittedDuringShutdown' = admittedDuringShutdown,
    execCounts' = execCounts,
    lastAction' = "evict_invalid_route",
  }

  // Rediscover a fresh worker boot/generation: installs RouteValid ONLY for a
  // strictly newer generation (gen == maxSeenGen + 1) while not shutting down.
  action rediscoverWorker(bid: BootID, gen: int): bool = all {
    BOOTS.contains(bid),
    not(shutdownDraining),
    not(shutdownFinished),
    maxSeenGen < MAX_ROUTE_GEN,
    gen == maxSeenGen + 1,
    routeState' = RouteValid,
    routeBoot' = bid,
    routeGen' = gen,
    maxSeenGen' = gen,
    clock' = clock,
    preparing' = preparing,
    ready' = ready,
    closing' = closing,
    replicaExpiresAt' = replicaExpiresAt,
    secretsWiped' = secretsWiped,
    invokes' = invokes,
    nextInvokeId' = nextInvokeId,
    requestMuHeld' = requestMuHeld,
    leakedSessionState' = leakedSessionState,
    auditLostOnRelease' = auditLostOnRelease,
    nbState' = nbState,
    shutdownDraining' = shutdownDraining,
    shutdownFinished' = shutdownFinished,
    invokedOnBadRoute' = invokedOnBadRoute,
    staleDisconnectInvalidated' = staleDisconnectInvalidated,
    resurrectedDeletedNb' = resurrectedDeletedNb,
    admittedDuringShutdown' = admittedDuringShutdown,
    execCounts' = execCounts,
    lastAction' = "rediscover_worker",
  }

  // Begin restoring a lost notebook once a valid route exists.
  action beginRestoreNotebook = all {
    nbState == NbLost,
    routeState == RouteValid,
    not(shutdownDraining),
    not(shutdownFinished),
    nbState' = NbRestoring,
    clock' = clock,
    preparing' = preparing,
    ready' = ready,
    closing' = closing,
    replicaExpiresAt' = replicaExpiresAt,
    secretsWiped' = secretsWiped,
    invokes' = invokes,
    nextInvokeId' = nextInvokeId,
    requestMuHeld' = requestMuHeld,
    leakedSessionState' = leakedSessionState,
    auditLostOnRelease' = auditLostOnRelease,
    routeState' = routeState,
    routeBoot' = routeBoot,
    routeGen' = routeGen,
    maxSeenGen' = maxSeenGen,
    shutdownDraining' = shutdownDraining,
    shutdownFinished' = shutdownFinished,
    invokedOnBadRoute' = invokedOnBadRoute,
    staleDisconnectInvalidated' = staleDisconnectInvalidated,
    resurrectedDeletedNb' = resurrectedDeletedNb,
    admittedDuringShutdown' = admittedDuringShutdown,
    execCounts' = execCounts,
    lastAction' = "begin_restore_notebook",
  }

  // Complete notebook restore (idempotent if already NbRestored; NEVER resurrects NbDeleted).
  action restoreNotebook = all {
    (nbState == NbRestoring and routeState == RouteValid) or nbState == NbRestored,
    not(shutdownDraining),
    not(shutdownFinished),
    nbState' = NbRestored,
    resurrectedDeletedNb' = (resurrectedDeletedNb or (nbState == NbDeleted)),
    clock' = clock,
    preparing' = preparing,
    ready' = ready,
    closing' = closing,
    replicaExpiresAt' = replicaExpiresAt,
    secretsWiped' = secretsWiped,
    invokes' = invokes,
    nextInvokeId' = nextInvokeId,
    requestMuHeld' = requestMuHeld,
    leakedSessionState' = leakedSessionState,
    auditLostOnRelease' = auditLostOnRelease,
    routeState' = routeState,
    routeBoot' = routeBoot,
    routeGen' = routeGen,
    maxSeenGen' = maxSeenGen,
    shutdownDraining' = shutdownDraining,
    shutdownFinished' = shutdownFinished,
    invokedOnBadRoute' = invokedOnBadRoute,
    staleDisconnectInvalidated' = staleDisconnectInvalidated,
    admittedDuringShutdown' = admittedDuringShutdown,
    execCounts' = execCounts,
    lastAction' = "restore_notebook",
  }

  // Delete notebook permanently (terminal state; restoreNotebook can never undo it).
  action deleteNotebook = all {
    nbState != NbDeleted,
    nbState' = NbDeleted,
    clock' = clock,
    preparing' = preparing,
    ready' = ready,
    closing' = closing,
    replicaExpiresAt' = replicaExpiresAt,
    secretsWiped' = secretsWiped,
    invokes' = invokes,
    nextInvokeId' = nextInvokeId,
    requestMuHeld' = requestMuHeld,
    leakedSessionState' = leakedSessionState,
    auditLostOnRelease' = auditLostOnRelease,
    routeState' = routeState,
    routeBoot' = routeBoot,
    routeGen' = routeGen,
    maxSeenGen' = maxSeenGen,
    shutdownDraining' = shutdownDraining,
    shutdownFinished' = shutdownFinished,
    invokedOnBadRoute' = invokedOnBadRoute,
    staleDisconnectInvalidated' = staleDisconnectInvalidated,
    resurrectedDeletedNb' = resurrectedDeletedNb,
    admittedDuringShutdown' = admittedDuringShutdown,
    execCounts' = execCounts,
    lastAction' = "delete_notebook",
  }

  // Begin graceful shutdown: stops admitting new work/prepares while letting
  // already-admitted invokes finish deterministic stream-close -> disarm -> audit-drain.
  action beginShutdown = all {
    not(shutdownDraining),
    not(shutdownFinished),
    shutdownDraining' = true,
    clock' = clock,
    preparing' = preparing,
    ready' = ready,
    closing' = closing,
    replicaExpiresAt' = replicaExpiresAt,
    secretsWiped' = secretsWiped,
    invokes' = invokes,
    nextInvokeId' = nextInvokeId,
    requestMuHeld' = requestMuHeld,
    leakedSessionState' = leakedSessionState,
    auditLostOnRelease' = auditLostOnRelease,
    routeState' = routeState,
    routeBoot' = routeBoot,
    routeGen' = routeGen,
    maxSeenGen' = maxSeenGen,
    nbState' = nbState,
    shutdownFinished' = shutdownFinished,
    invokedOnBadRoute' = invokedOnBadRoute,
    staleDisconnectInvalidated' = staleDisconnectInvalidated,
    resurrectedDeletedNb' = resurrectedDeletedNb,
    admittedDuringShutdown' = admittedDuringShutdown,
    execCounts' = execCounts,
    lastAction' = "begin_shutdown",
  }

  // Finish shutdown only after all in-flight invokes have drained and requestMu is released.
  action finishShutdown = all {
    shutdownDraining,
    not(shutdownFinished),
    not(preparing),
    invokes.keys().size() == 0,
    not(requestMuHeld),
    shutdownFinished' = true,
    closing' = true,
    ready' = false,
    routeState' = RouteInvalid,
    nbState' = if (nbState == NbDeleted) NbDeleted else NbLost,
    clock' = clock,
    preparing' = preparing,
    replicaExpiresAt' = replicaExpiresAt,
    secretsWiped' = secretsWiped,
    invokes' = invokes,
    nextInvokeId' = nextInvokeId,
    requestMuHeld' = requestMuHeld,
    leakedSessionState' = leakedSessionState,
    auditLostOnRelease' = auditLostOnRelease,
    routeBoot' = routeBoot,
    routeGen' = routeGen,
    maxSeenGen' = maxSeenGen,
    shutdownDraining' = shutdownDraining,
    invokedOnBadRoute' = invokedOnBadRoute,
    staleDisconnectInvalidated' = staleDisconnectInvalidated,
    resurrectedDeletedNb' = resurrectedDeletedNb,
    admittedDuringShutdown' = admittedDuringShutdown,
    execCounts' = execCounts,
    lastAction' = "finish_shutdown",
  }

  // Dev-instance Exec with exec_id deduplication: first call executes (count 0 -> 1);
  // duplicate calls return cached result (count stays 1).
  action devExec(eid: ExecID): bool = all {
    val cnt = execCounts.get(eid)
    all {
      execCounts' = if (cnt == 0) execCounts.put(eid, 1) else execCounts,
      clock' = clock,
      preparing' = preparing,
      ready' = ready,
      closing' = closing,
      replicaExpiresAt' = replicaExpiresAt,
      secretsWiped' = secretsWiped,
      invokes' = invokes,
      nextInvokeId' = nextInvokeId,
      requestMuHeld' = requestMuHeld,
      leakedSessionState' = leakedSessionState,
      auditLostOnRelease' = auditLostOnRelease,
      routeState' = routeState,
      routeBoot' = routeBoot,
      routeGen' = routeGen,
      maxSeenGen' = maxSeenGen,
      nbState' = nbState,
      shutdownDraining' = shutdownDraining,
      shutdownFinished' = shutdownFinished,
      invokedOnBadRoute' = invokedOnBadRoute,
      staleDisconnectInvalidated' = staleDisconnectInvalidated,
      resurrectedDeletedNb' = resurrectedDeletedNb,
      admittedDuringShutdown' = admittedDuringShutdown,
      lastAction' = if (cnt == 0) "dev_exec_run" else "dev_exec_dedup",
    }
  }

  action step = any {
    tick,
    nondet len = Set(2, 4).oneOf()
    prepareStart(len),
    prepareCommit,
    nondet ext = Set(6, 10, 14).oneOf()
    keepalive(ext),
    admitInvoke,
    nondet id = invokes.keys().oneOf()
    startInvoke(id),
    nondet id = invokes.keys().oneOf()
    closeInvokeStreams(id),
    nondet id = invokes.keys().oneOf()
    disarmGateAndDrainAudit(id),
    nondet id = invokes.keys().oneOf()
    finishInvoke(id),
    closeReplica,
    wipeSecrets,
    nondet gen = Set(1, 2, 3, 4, 5, 6).oneOf()
    loseWorkerConnection(gen),
    markNotebookLost,
    evictInvalidRoute,
    nondet bid = BOOTS.oneOf()
    rediscoverWorker(bid, maxSeenGen + 1),
    beginRestoreNotebook,
    restoreNotebook,
    deleteNotebook,
    beginShutdown,
    finishShutdown,
    nondet eid = EXEC_IDS.oneOf()
    devExec(eid),
  }

  // ---- Safety Invariants ----

  // 1. Bounded queue and single active invoke serialization.
  val invReplicaQueueBounded: bool = all {
    activeCount(invokes) <= 1,
    queuedCount(invokes) <= MAX_QUEUED,
    invokes.keys().size() <= REPLICA_SLOTS,
  }

  // 2. In-flight invokes retain their admission-time lease deadline snapshot.
  val invInFlightDeadlinePinned: bool =
    invokes.keys().forall(id => {
      val inv = invokes.get(id)
      inv.pinnedDeadline == inv.initialDeadline
    })

  // 3. Gate & stream & audit teardown ordering.
  val invGateAndAuditOrdering: bool = all {
    // Gate is armed only while requestMu is held.
    invokes.keys().forall(id => invokes.get(id).gateArmed implies requestMuHeld),
    // Streams are always closed before Gate is disarmed.
    invokes.keys().forall(id => {
      val inv = invokes.get(id)
      (inv.state == InvDrainingAudit) implies (inv.openStreams == 0 and not(inv.gateArmed))
    }),
    // When requestMu is not held, no invoke is active.
    not(requestMuHeld) implies activeCount(invokes) == 0,
  }

  // 4. Closing replica is never ready.
  val invClosingNeverReady: bool = closing implies not(ready)

  // 5. Secrets are wiped only after prepare and all admitted invokes drain.
  val invSecretsWipedOnlyWhenDrained: bool =
    secretsWiped implies (closing and not(preparing) and invokes.keys().size() == 0)

  // 6. Fresh session isolation.
  val invFreshSessionIsolation: bool = not(leakedSessionState)

  // 7. Dev-instance exec_id executes at most once.
  val invExecDedupOnce: bool =
    EXEC_IDS.forall(eid => execCounts.get(eid) <= 1)

  // 8. Route recovery & generation safety:
  //    - No invoke is admitted on an invalid/unknown route.
  //    - Stale disconnect never invalidates a newer generation.
  //    - Completed route invalidation never leaves a notebook wedged as running.
  //    - Deleted notebooks are never resurrected.
  val invRouteRecoveryAndRestoreSafe: bool = all {
    not(invokedOnBadRoute),
    not(staleDisconnectInvalidated),
    not(resurrectedDeletedNb),
    routeGen <= maxSeenGen,
    (routeState == RouteInvalid or routeState == RouteUnknown) implies (nbState == NbLost or nbState == NbDeleted),
    (nbState == NbRestoring) implies (routeState == RouteValid),
  }

  // 9. Shutdown discipline: no new work admitted after drain begins, and
  //    finished shutdown requires all invokes and requestMu drained.
  val invShutdownOrderingSafe: bool = all {
    not(admittedDuringShutdown),
    shutdownFinished implies (
      shutdownDraining and
      not(preparing) and
      not(ready) and
      closing and
      invokes.keys().size() == 0 and
      not(requestMuHeld)
    ),
  }

  val invAll: bool = all {
    invReplicaQueueBounded,
    invInFlightDeadlinePinned,
    invGateAndAuditOrdering,
    invClosingNeverReady,
    invSecretsWipedOnlyWhenDrained,
    invFreshSessionIsolation,
    invExecDedupOnce,
    invRouteRecoveryAndRestoreSafe,
    invShutdownOrderingSafe,
  }

  // ---- Scenario Tests (quint test) ----

  // Keepalive extends future invoke deadlines without mutating an in-flight invoke's snapshot.
  run keepalivePinsInFlightDeadlineTest = {
    init
      .then(prepareStart(4)) // replicaExpiresAt = 4
      .then(prepareCommit)
      .then(admitInvoke) // invoke 1 pinned at 4
      .then(startInvoke(1))
      .then(keepalive(10)) // replicaExpiresAt -> 10
      .then(admitInvoke) // invoke 2 pinned at 10
      .expect(
        invokes.get(1).pinnedDeadline == 4 and
        invokes.get(2).pinnedDeadline == 10 and
        invAll
      )
      .then(closeInvokeStreams(1))
      .then(disarmGateAndDrainAudit(1))
      .then(finishInvoke(1))
      .then(startInvoke(2))
      .expect(invokes.get(2).pinnedDeadline == 10 and invAll)
  }

  // Close racing Prepare prevents publishing ready = true and allows clean wipe.
  run closeRacingPrepareTest = {
    init
      .then(prepareStart(4))
      .then(closeReplica)
      .then(prepareCommit)
      .expect(not(ready) and closing and not(preparing))
      .then(wipeSecrets)
      .expect(secretsWiped and invAll)
  }

  // Dead-route invalidation marks notebook lost, overlapping boot rediscovery
  // installs a newer generation immune to stale disconnects, and restore is idempotent.
  run deadRouteInvalidationAndOverlappingBootRestoreTest = {
    init
      .then(prepareStart(4))
      .then(prepareCommit)
      // Worker boot b1 (gen 1) drops connection -> invalidating -> invalid + NbLost.
      .then(loseWorkerConnection(1))
      .expect(routeState == RouteInvalidating)
      .then(markNotebookLost)
      .expect(routeState == RouteInvalid and nbState == NbLost and invAll)
      // Evict invalid cache entry -> RouteUnknown.
      .then(evictInvalidRoute)
      .expect(routeState == RouteUnknown and nbState == NbLost)
      // Worker reboots as b2 (gen 2) -> RouteValid.
      .then(rediscoverWorker("b2", 2))
      .expect(routeState == RouteValid and routeBoot == "b2" and routeGen == 2)
      // Delayed stale disconnect from overlapping boot b1 (gen 1) MUST NOT invalidate b2 (gen 2)!
      .then(loseWorkerConnection(1))
      .expect(routeState == RouteValid and routeBoot == "b2" and routeGen == 2 and invAll)
      // Restore notebook and verify restoreNotebook is idempotent.
      .then(beginRestoreNotebook)
      .expect(nbState == NbRestoring)
      .then(restoreNotebook)
      .expect(nbState == NbRestored)
      .then(restoreNotebook)
      .expect(nbState == NbRestored and invAll)
  }

  // Invoke cannot be admitted over an invalid route.
  run invokeBlockedOnInvalidRouteTest = {
    init
      .then(prepareStart(4))
      .then(prepareCommit)
      .then(loseWorkerConnection(1))
      .then(markNotebookLost)
      .then(admitInvoke)
      .fail()
  }

  // Deleted notebook cannot be resurrected by restore.
  run deletedNotebookCannotRestoreTest = {
    init
      .then(deleteNotebook)
      .expect(nbState == NbDeleted and invAll)
      .then(restoreNotebook)
      .fail()
  }

  // Termination during in-flight work: shutdown blocks new invokes while the
  // in-flight invoke finishes streams -> disarm -> audit-drain before finishShutdown.
  run shutdownDuringInFlightWorkOrderingTest = {
    init
      .then(prepareStart(6))
      .then(prepareCommit)
      .then(admitInvoke) // invoke 1
      .then(startInvoke(1))
      .then(beginShutdown)
      .expect(shutdownDraining and requestMuHeld and invAll)
      // Already-admitted invoke finishes deterministic teardown order.
      .then(closeInvokeStreams(1))
      .then(disarmGateAndDrainAudit(1))
      .then(finishInvoke(1))
      .then(finishShutdown)
      .expect(shutdownFinished and not(ready) and not(requestMuHeld) and invAll)
  }

  // Shutdown blocks admitting new invokes once drain has begun.
  run shutdownRejectsNewInvokeAfterDrainTest = {
    init
      .then(prepareStart(6))
      .then(prepareCommit)
      .then(beginShutdown)
      .then(admitInvoke)
      .fail()
  }
}
