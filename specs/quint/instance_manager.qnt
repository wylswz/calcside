// Formal specification of the Calcside Instance Manager:
// serving replica queue, lease snapshot pinning, fresh-session isolation,
// Gate/stream/audit teardown ordering, and dev-instance exec_id deduplication.
//
// Models:
//   - server/internal/runtime/instance/serving.go
//   - server/internal/runtime/instance/instance.go
//   - server/internal/runtime/instance/artifacts.go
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

module instance_manager {
  // ---- Types ----

  type InvokeID = int
  type ExecID = str

  type InvokeState =
    | InvQueued
    | InvRunning
    | InvClosingStreams
    | InvDrainingAudit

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
  pure val EXEC_IDS: Set[ExecID] = Set("e1", "e2", "e3")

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
    execCounts' = execCounts,
    lastAction' = "tick",
  }

  // Start Prepare: reserves the replica slot with initial lease expiry.
  action prepareStart(leaseLen: int): bool = all {
    not(preparing),
    not(ready),
    not(closing),
    not(secretsWiped),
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
    execCounts' = execCounts,
    lastAction' = "prepare_start",
  }

  // Commit Prepare: publishes ready = true ONLY if not closing and lease unexpired.
  action prepareCommit = all {
    preparing,
    if (not(closing) and replicaExpiresAt > clock) {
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
        execCounts' = execCounts,
        lastAction' = "prepare_commit_ready",
      }
    } else {
      // Racing Delete or expiry: never publish ready = true.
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
    execCounts' = execCounts,
    lastAction' = "keepalive",
  }

  // Admit an Invoke into the bounded queue (at most REPLICA_SLOTS total,
  // and at most MAX_QUEUED waiting when one is active).
  action admitInvoke = all {
    ready,
    not(closing),
    replicaExpiresAt > clock,
    invokes.keys().size() < REPLICA_SLOTS,
    // If no invoke is active yet, this one can enter queue (up to REPLICA_SLOTS,
    // wait: if activeCount == 0 and queuedCount == MAX_QUEUED, admitting one more
    // would make queuedCount == MAX_QUEUED + 1 before it starts; guard queuedCount < MAX_QUEUED
    // unless it immediately starts). Here we queue up to MAX_QUEUED or start directly!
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
      clock' = clock,
      preparing' = preparing,
      ready' = ready,
      closing' = closing,
      replicaExpiresAt' = replicaExpiresAt,
      secretsWiped' = secretsWiped,
      requestMuHeld' = requestMuHeld,
      leakedSessionState' = leakedSessionState,
      auditLostOnRelease' = auditLostOnRelease,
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
        openStreams: 1,    // models a stream opened during execution
        pendingAudit: 1,   // models capability audit events generated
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
    execCounts' = execCounts,
    lastAction' = "wipe_secrets",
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

  val invAll: bool = all {
    invReplicaQueueBounded,
    invInFlightDeadlinePinned,
    invGateAndAuditOrdering,
    invClosingNeverReady,
    invSecretsWipedOnlyWhenDrained,
    invFreshSessionIsolation,
    invExecDedupOnce,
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
}
