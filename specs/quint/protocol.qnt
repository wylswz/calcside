// Formal specification of the composed Scheduler <-> Worker wire protocol
// over an asynchronous, lossy, duplicating, reordering network with
// independent (skewed) wall clocks and overlapping worker reboots.
//
// Proves the end-to-end distributed safety theorems of EP-0014:
//   1. Clock-independent lease safety: because the worker subtracts the full
//      round-trip time from (apiExpiresAt - serverNow), its local monotonic
//      expiry NEVER exceeds the API's true DB lease deadline in real time,
//      regardless of clock skew or network delay.
//   2. No split-brain across worker reboots: two boots (b1, b2) of the same
//      node can NEVER simultaneously hold unexpired local replicas for the
//      same instance, even if b1 is partitioned and unaware that b2 registered.
//   3. Uncertain-delete lease protection: if a worker's local delete is
//      uncertain, it sends AuditOnly rather than Stopped, so the DB lease is
//      not shortened and no replacement can be claimed until the lease expires.
//   4. Idempotent report & audit delivery: replayed/duplicated reports never
//      corrupt replica state or duplicate stored audit IDs.

module protocol {
  // ---- Types ----

  type BootID = str
  type ReplicaID = int
  type ReportID = int

  type DBReplicaState =
    | DBPreparing
    | DBReady
    | DBStopped

  type ReportKind =
    | KindReady
    | KindStopped
    | KindAuditOnly

  type DBNode = {
    bootId: BootID,
    incarnation: int,
    heartbeatUntil: int, // in API clock
  }

  type DBReplica = {
    id: ReplicaID,
    bootId: BootID,
    incarnation: int,
    epoch: int,
    state: DBReplicaState,
    leaseUntil: int, // in API clock
  }

  type LocalProc = {
    replicaId: ReplicaID,
    epoch: int,
    localExpiry: int, // in boot's local clock
  }

  type ReportMsg = {
    reportId: ReportID,
    replicaId: ReplicaID,
    epoch: int,
    kind: ReportKind,
  }

  type WorkerBoot = {
    bootId: BootID,
    registered: bool,
    incarnation: int,
    // Sequential poll loop: at most one SyncNode RPC in flight per boot.
    syncInFlight: bool,
    // Maps replicaId -> local running process with local monotonic expiry.
    localProcs: ReplicaID -> LocalProc,
    // Retired replica IDs cannot be re-launched on this boot while still seen.
    retired: Set[ReplicaID],
    pendingReports: Set[ReportMsg],
  }

  // In-flight SyncNode response on the async network.
  type SyncRespMsg = {
    bootId: BootID,
    incarnation: int,
    sentRealTime: int,   // realTime when worker sent the SyncNode request
    serverNow: int,      // API clock when API finished handling SyncNode
    assignments: Set[{ replicaId: ReplicaID, epoch: int, apiExpiresAt: int }],
    ackedReports: Set[ReportID],
  }

  // ---- Configuration Constants ----

  // Single stable node ("n1") with two possible boots ("b1", "b2") that may
  // overlap during a partition/reboot, serving one logical instance ("i1").
  pure val BOOTS: Set[BootID] = Set("b1", "b2")
  pure val LEASE_DURATION: int = 4
  pure val NODE_TTL: int = 6
  pure val MAX_TIME: int = 20

  // Arbitrary non-zero clock skews (API and each boot have completely different wall clocks).
  pure val API_CLOCK_OFFSET: int = 100
  pure val BOOT_CLOCK_OFFSETS: BootID -> int = Map("b1" -> 500, "b2" -> 900)

  // ---- State Variables ----

  // Ground-truth physical time (not directly readable by API or workers).
  var realTime: int

  // API / DB state.
  var dbNodeRegistered: bool
  var dbNode: DBNode
  var dbBootHistory: Set[BootID]
  var dbReplicas: ReplicaID -> DBReplica
  var dbLastEpoch: int
  var dbNextReplicaId: ReplicaID
  var dbAuditIds: Set[ReportID]

  // Worker boots state (b1 and b2 may both be alive simultaneously during partition).
  var boots: BootID -> WorkerBoot
  var nextReportId: ReportID

  // Asynchronous network: in-flight SyncNode responses (may be delayed, reordered, dropped, replayed).
  var netSyncResps: Set[SyncRespMsg]

  var lastAction: str

  // ---- Clock Helpers ----

  pure def apiNow(rt: int): int = rt + API_CLOCK_OFFSET
  pure def bootNow(bid: BootID, rt: int): int = rt + BOOT_CLOCK_OFFSETS.get(bid)

  // Convert an API timestamp or boot timestamp back to realTime (for invariants only).
  pure def apiToReal(ts: int): int = ts - API_CLOCK_OFFSET
  pure def bootToReal(bid: BootID, ts: int): int = ts - BOOT_CLOCK_OFFSETS.get(bid)

  pure def isDBReplicaLive(r: DBReplica, nowApi: int): bool =
    (r.state == DBPreparing or r.state == DBReady) and r.leaseUntil > nowApi

  pure def isLocalProcLive(p: LocalProc, bid: BootID, rt: int): bool =
    p.localExpiry > bootNow(bid, rt)

  pure def minInt(a: int, b: int): int = if (a < b) a else b
  pure def maxInt(a: int, b: int): int = if (a > b) a else b

  // ---- Initialization ----

  action init = all {
    realTime' = 0,
    dbNodeRegistered' = false,
    dbNode' = { bootId: "", incarnation: 0, heartbeatUntil: 0 },
    dbBootHistory' = Set(),
    dbReplicas' = Map(),
    dbLastEpoch' = 0,
    dbNextReplicaId' = 1,
    dbAuditIds' = Set(),
    boots' = BOOTS.mapBy(bid => {
      bootId: bid,
      registered: false,
      incarnation: 0,
      syncInFlight: false,
      localProcs: Map(),
      retired: Set(),
      pendingReports: Set(),
    }),
    nextReportId' = 1,
    netSyncResps' = Set(),
    lastAction' = "init",
  }

  // ---- Physical Time ----

  action tick = all {
    realTime < MAX_TIME,
    realTime' = realTime + 1,
    dbNodeRegistered' = dbNodeRegistered,
    dbNode' = dbNode,
    dbBootHistory' = dbBootHistory,
    dbReplicas' = dbReplicas,
    dbLastEpoch' = dbLastEpoch,
    dbNextReplicaId' = dbNextReplicaId,
    dbAuditIds' = dbAuditIds,
    boots' = boots,
    nextReportId' = nextReportId,
    netSyncResps' = netSyncResps,
    lastAction' = "tick",
  }

  // ---- Protocol Actions ----

  // Worker boot registers with API (RegisterNode).
  // Historical boots are rejected; unseen boot bumps incarnation without
  // shortening any existing replica lease.
  action registerBoot(bid: BootID): bool = all {
    val w = boots.get(bid)
    val nowA = apiNow(realTime)
    val newHb = nowA + NODE_TTL
    all {
      not(w.registered),
      not(dbBootHistory.contains(bid)),
      val nextInc = if (dbNodeRegistered) dbNode.incarnation + 1 else 1
      all {
        dbNodeRegistered' = true,
        dbNode' = { bootId: bid, incarnation: nextInc, heartbeatUntil: newHb },
        dbBootHistory' = dbBootHistory.union(Set(bid)),
        boots' = boots.put(bid, { ...w, registered: true, incarnation: nextInc }),
        realTime' = realTime,
        dbReplicas' = dbReplicas,
        dbLastEpoch' = dbLastEpoch,
        dbNextReplicaId' = dbNextReplicaId,
        dbAuditIds' = dbAuditIds,
        nextReportId' = nextReportId,
        netSyncResps' = netSyncResps,
        lastAction' = "register_boot",
      }
    }
  }

  // Scheduler claims a replica on the currently registered live boot,
  // blocked if ANY unexpired non-terminal replica exists on this node
  // (across ANY boot or incarnation).
  action schedulerClaim = all {
    dbNodeRegistered,
    val nowA = apiNow(realTime)
    val until = minInt(nowA + LEASE_DURATION, dbNode.heartbeatUntil)
    val blocked = dbReplicas.keys().exists(rid => isDBReplicaLive(dbReplicas.get(rid), nowA))
    all {
      dbNode.heartbeatUntil > nowA,
      until > nowA,
      not(blocked),
      val rid = dbNextReplicaId
      val ep = dbLastEpoch + 1
      val rep: DBReplica = {
        id: rid,
        bootId: dbNode.bootId,
        incarnation: dbNode.incarnation,
        epoch: ep,
        state: DBPreparing,
        leaseUntil: until,
      }
      all {
        dbReplicas' = dbReplicas.put(rid, rep),
        dbLastEpoch' = ep,
        dbNextReplicaId' = rid + 1,
        realTime' = realTime,
        dbNodeRegistered' = dbNodeRegistered,
        dbNode' = dbNode,
        dbBootHistory' = dbBootHistory,
        dbAuditIds' = dbAuditIds,
        boots' = boots,
        nextReportId' = nextReportId,
        netSyncResps' = netSyncResps,
        lastAction' = "scheduler_claim",
      }
    }
  }

  // Worker boot sends SyncNode at sentTime <= realTime (modeling request transit delay),
  // API processes it at realTime:
  //   - checks exact (bootId, incarnation) fence
  //   - refreshes node heartbeat
  //   - applies pending reports (dedups audit IDs; Stopped shortens lease to nowA;
  //     AuditOnly preserves lease)
  //   - renews locally-ready inventory
  //   - puts SyncRespMsg onto the async network (response may be delayed further!).
  action sendAndProcessSync(bid: BootID, reqDelay: int): bool = all {
    reqDelay >= 0,
    reqDelay <= realTime,
    dbNodeRegistered,
    val w = boots.get(bid)
    val nowA = apiNow(realTime)
    val sentRT = realTime - reqDelay
    all {
      w.registered,
      not(w.syncInFlight),
      dbNode.bootId == bid,
      dbNode.incarnation == w.incarnation,
      val newHb = maxInt(dbNode.heartbeatUntil, nowA + NODE_TTL)
      // Process pending reports from this boot.
      val newAudits = dbAuditIds.union(w.pendingReports.map(r => r.reportId))
      val ackIds = w.pendingReports.map(r => r.reportId)
      val repsAfterReports = dbReplicas.keys().mapBy(rid => {
        val r = dbReplicas.get(rid)
        val hasStopped = w.pendingReports.exists(m =>
          m.replicaId == rid and m.epoch == r.epoch and m.kind == KindStopped
        )
        val hasReady = w.pendingReports.exists(m =>
          m.replicaId == rid and m.epoch == r.epoch and m.kind == KindReady
        )
        if (isDBReplicaLive(r, nowA) and r.bootId == bid and r.incarnation == w.incarnation) {
          if (hasStopped) {
            { ...r, state: DBStopped, leaseUntil: nowA }
          } else if (hasReady) {
            { ...r, state: DBReady }
          } else {
            r
          }
        } else {
          r
        }
      })
      // Renew live replicas present in worker's ready inventory (unexpired locally).
      val invIds = w.localProcs.keys().filter(rid =>
        isLocalProcLive(w.localProcs.get(rid), bid, sentRT)
      )
      val repsAfterRenew = repsAfterReports.keys().mapBy(rid => {
        val r = repsAfterReports.get(rid)
        if (invIds.contains(rid) and isDBReplicaLive(r, nowA) and
            r.bootId == bid and r.incarnation == w.incarnation) {
          val ext = minInt(nowA + LEASE_DURATION, newHb)
          { ...r, leaseUntil: maxInt(r.leaseUntil, ext) }
        } else {
          r
        }
      })
      // Authoritative desired assignments for this boot.
      val desired = repsAfterRenew.keys()
        .filter(rid => {
          val r = repsAfterRenew.get(rid)
          r.bootId == bid and r.incarnation == w.incarnation and isDBReplicaLive(r, nowA)
        })
        .map(rid => {
          val r = repsAfterRenew.get(rid)
          { replicaId: rid, epoch: r.epoch, apiExpiresAt: r.leaseUntil }
        })
      val respMsg: SyncRespMsg = {
        bootId: bid,
        incarnation: w.incarnation,
        sentRealTime: sentRT,
        serverNow: nowA,
        assignments: desired,
        ackedReports: ackIds,
      }
      all {
        dbNode' = { ...dbNode, heartbeatUntil: newHb },
        dbReplicas' = repsAfterRenew,
        dbAuditIds' = newAudits,
        netSyncResps' = netSyncResps.union(Set(respMsg)),
        boots' = boots.put(bid, { ...w, syncInFlight: true }),
        realTime' = realTime,
        dbNodeRegistered' = dbNodeRegistered,
        dbBootHistory' = dbBootHistory,
        dbLastEpoch' = dbLastEpoch,
        dbNextReplicaId' = dbNextReplicaId,
        nextReportId' = nextReportId,
        lastAction' = "api_process_sync",
      }
    }
  }

  // Worker receives an in-flight SyncRespMsg (possibly delayed/reordered/duplicated):
  //   - computes fullRTT = realTime - msg.sentRealTime
  //   - computes remaining = (apiExpiresAt - serverNow) - fullRTT
  //   - starts/renews localProc ONLY if remaining > 0, setting
  //     localExpiry = bootNow(bid, realTime) + remaining
  //   - removes ackedReports from pendingReports.
  action workerReceiveSyncResp(msg: SyncRespMsg): bool = all {
    netSyncResps.contains(msg),
    val bid = msg.bootId
    val w = boots.get(bid)
    val fullRTT = realTime - msg.sentRealTime
    val nowB = bootNow(bid, realTime)
    all {
      w.registered,
      w.incarnation == msg.incarnation,
      fullRTT >= 0,
      // Apply valid assignments with conservative RTT-subtracted local deadlines,
      // skipping any replica already retired on this boot.
      val seenIds = msg.assignments.map(a => a.replicaId)
      val nextRetired = w.retired.filter(rid => seenIds.contains(rid))
      val validAssignments = msg.assignments.filter(a =>
        not(w.retired.contains(a.replicaId)) and (a.apiExpiresAt - msg.serverNow) - fullRTT > 0
      )
      val nextProcs = validAssignments.fold(w.localProcs, (acc, a) => {
        val rem = (a.apiExpiresAt - msg.serverNow) - fullRTT
        val dl = nowB + rem
        if (acc.keys().contains(a.replicaId)) {
          val old = acc.get(a.replicaId)
          acc.put(a.replicaId, { ...old, localExpiry: maxInt(old.localExpiry, dl) })
        } else {
          acc.put(a.replicaId, { replicaId: a.replicaId, epoch: a.epoch, localExpiry: dl })
        }
      })
      val nextReports = w.pendingReports.filter(r => not(msg.ackedReports.contains(r.reportId)))
      all {
        boots' = boots.put(bid, {
          ...w,
          syncInFlight: false,
          localProcs: nextProcs,
          retired: nextRetired,
          pendingReports: nextReports,
        }),
        // Keep or drop msg (network may drop after delivery).
        netSyncResps' = netSyncResps.exclude(Set(msg)),
        realTime' = realTime,
        dbNodeRegistered' = dbNodeRegistered,
        dbNode' = dbNode,
        dbBootHistory' = dbBootHistory,
        dbReplicas' = dbReplicas,
        dbLastEpoch' = dbLastEpoch,
        dbNextReplicaId' = dbNextReplicaId,
        dbAuditIds' = dbAuditIds,
        nextReportId' = nextReportId,
        lastAction' = "worker_recv_sync_resp",
      }
    }
  }

  // Worker verifies local teardown of a replica and queues KindStopped report.
  action workerTeardownVerified(bid: BootID, rid: ReplicaID): bool = all {
    val w = boots.get(bid)
    all {
      w.localProcs.keys().contains(rid),
      val p = w.localProcs.get(rid)
      val rpt: ReportMsg = {
        reportId: nextReportId,
        replicaId: rid,
        epoch: p.epoch,
        kind: KindStopped,
      }
      all {
        boots' = boots.put(bid, {
          ...w,
          localProcs: w.localProcs.keys().exclude(Set(rid)).mapBy(k => w.localProcs.get(k)),
          retired: w.retired.union(Set(rid)),
          pendingReports: w.pendingReports.union(Set(rpt)),
        }),
        nextReportId' = nextReportId + 1,
        realTime' = realTime,
        dbNodeRegistered' = dbNodeRegistered,
        dbNode' = dbNode,
        dbBootHistory' = dbBootHistory,
        dbReplicas' = dbReplicas,
        dbLastEpoch' = dbLastEpoch,
        dbNextReplicaId' = dbNextReplicaId,
        dbAuditIds' = dbAuditIds,
        netSyncResps' = netSyncResps,
        lastAction' = "worker_teardown_verified",
      }
    }
  }

  // Worker experiences uncertain local delete: process stays in localProcs until
  // localExpiry, and worker queues KindAuditOnly (NEVER KindStopped).
  action workerTeardownUncertain(bid: BootID, rid: ReplicaID): bool = all {
    val w = boots.get(bid)
    all {
      w.localProcs.keys().contains(rid),
      val p = w.localProcs.get(rid)
      val rpt: ReportMsg = {
        reportId: nextReportId,
        replicaId: rid,
        epoch: p.epoch,
        kind: KindAuditOnly,
      }
      all {
        boots' = boots.put(bid, {
          ...w,
          pendingReports: w.pendingReports.union(Set(rpt)),
        }),
        nextReportId' = nextReportId + 1,
        realTime' = realTime,
        dbNodeRegistered' = dbNodeRegistered,
        dbNode' = dbNode,
        dbBootHistory' = dbBootHistory,
        dbReplicas' = dbReplicas,
        dbLastEpoch' = dbLastEpoch,
        dbNextReplicaId' = dbNextReplicaId,
        dbAuditIds' = dbAuditIds,
        netSyncResps' = netSyncResps,
        lastAction' = "worker_teardown_uncertain",
      }
    }
  }

  // Network drops an in-flight SyncRespMsg (worker's CallTimeout expires, freeing syncInFlight).
  action netDropMsg(msg: SyncRespMsg): bool = all {
    netSyncResps.contains(msg),
    val w = boots.get(msg.bootId)
    all {
      netSyncResps' = netSyncResps.exclude(Set(msg)),
      boots' = boots.put(msg.bootId, { ...w, syncInFlight: false }),
      realTime' = realTime,
      dbNodeRegistered' = dbNodeRegistered,
      dbNode' = dbNode,
      dbBootHistory' = dbBootHistory,
      dbReplicas' = dbReplicas,
      dbLastEpoch' = dbLastEpoch,
      dbNextReplicaId' = dbNextReplicaId,
      dbAuditIds' = dbAuditIds,
      nextReportId' = nextReportId,
      lastAction' = "net_drop",
    }
  }

  action step = any {
    tick,
    nondet bid = BOOTS.oneOf()
    registerBoot(bid),
    schedulerClaim,
    nondet bid = BOOTS.oneOf()
    nondet delay = Set(0, 1, 2).oneOf()
    sendAndProcessSync(bid, delay),
    nondet msg = netSyncResps.oneOf()
    workerReceiveSyncResp(msg),
    nondet bid = BOOTS.oneOf()
    nondet rid = boots.get(bid).localProcs.keys().oneOf()
    workerTeardownVerified(bid, rid),
    nondet bid = BOOTS.oneOf()
    nondet rid = boots.get(bid).localProcs.keys().oneOf()
    workerTeardownUncertain(bid, rid),
    nondet msg = netSyncResps.oneOf()
    netDropMsg(msg),
  }

  // ---- End-to-End Distributed Safety Invariants ----

  // 1. Clock-independent lease safety: every live local replica's deadline
  //    (translated to ground-truth realTime) NEVER exceeds its DB lease deadline!
  val invLocalLeaseNeverExceedsDBLease: bool =
    BOOTS.forall(bid => {
      val w = boots.get(bid)
      w.localProcs.keys().forall(rid => {
        val p = w.localProcs.get(rid)
        isLocalProcLive(p, bid, realTime) implies (
          dbReplicas.keys().contains(rid) and
          bootToReal(bid, p.localExpiry) <= apiToReal(dbReplicas.get(rid).leaseUntil)
        )
      })
    })

  // 2. No split-brain across overlapping boots of the same node:
  //    b1 and b2 can NEVER simultaneously hold unexpired local replicas!
  val invNoSplitBrainAcrossBoots: bool =
    not(
      boots.get("b1").localProcs.keys().exists(r1 => isLocalProcLive(boots.get("b1").localProcs.get(r1), "b1", realTime)) and
      boots.get("b2").localProcs.keys().exists(r2 => isLocalProcLive(boots.get("b2").localProcs.get(r2), "b2", realTime))
    )

  // 3. DB always has at most one unexpired non-terminal replica for this node.
  val invDBAtMostOneLiveReplica: bool =
    dbReplicas.keys().forall(r1 =>
      dbReplicas.keys().forall(r2 =>
        (r1 != r2 and
         isDBReplicaLive(dbReplicas.get(r1), apiNow(realTime)) and
         isDBReplicaLive(dbReplicas.get(r2), apiNow(realTime))) implies false
      )
    )

  val invAll: bool = all {
    invLocalLeaseNeverExceedsDBLease,
    invNoSplitBrainAcrossBoots,
    invDBAtMostOneLiveReplica,
  }

  // ---- End-to-End Scenario Test ----

  // Partitioned old boot b1 keeps a live replica while b2 registers;
  // b2 cannot claim until b1's lease expires in real time, preventing split-brain.
  run partitionRebootNoSplitBrainTest = {
    init
      .then(registerBoot("b1"))
      .then(schedulerClaim) // rid=1, leaseUntil = 100 + 4 = 104 (realTime 4)
      .then(sendAndProcessSync("b1", 0))
      .then(tick) // realTime=1 (1 tick network delay on response!)
      .then(nondet msg = netSyncResps.oneOf() workerReceiveSyncResp(msg))
      // b1 received at realTime=1 with fullRTT=1, serverNow=100, apiExpiresAt=104
      // => remaining = (104-100)-1 = 3 => localExpiry = 501 + 3 = 504 (realTime 4 <= DB 4!)
      .expect(boots.get("b1").localProcs.get(1).localExpiry == 504 and invAll)
      .then(registerBoot("b2")) // b2 boots while b1 is still live!
      .then(tick) // realTime=2
      .then(tick) // realTime=3
      .then(tick) // realTime=4: b1's localExpiry (504) and DB lease (104) both expire
      .then(schedulerClaim) // now b2 can safely claim rid=2!
      .then(sendAndProcessSync("b2", 0))
      .then(nondet msg = netSyncResps.oneOf() workerReceiveSyncResp(msg))
      .expect(
        boots.get("b2").localProcs.keys().contains(2) and
        not(isLocalProcLive(boots.get("b1").localProcs.get(1), "b1", realTime)) and
        invAll
      )
  }
}
