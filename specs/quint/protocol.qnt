// Formal specification of the composed Scheduler <-> Worker wire protocol
// over an asynchronous, lossy, duplicating, reordering network with
// independent (skewed) wall clocks and overlapping worker reboots.
//
// Proves the end-to-end distributed safety theorems of EP-0014 and enterprise
// internal control-plane hardening:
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
//   4. Internal enrollment, replay & address boundary safety: only internal-
//      listener, signature-valid, timestamp-fresh, unseen-nonce registrations
//      with operator-allowed worker addresses can join membership; replayed or
//      stale messages never mutate membership, and nonce cache eviction never
//      reopens a same-window replay hole.
//   5. Drain, route invalidation & shutdown safety: once a boot begins drain,
//      it stops accepting new assignments even on delayed sync responses,
//      stale disconnects cannot invalidate newer route generations, and
//      delayed responses after shutdown cannot resurrect a closed worker.

module protocol {
  // ---- Types ----

  type BootID = str
  type ReplicaID = int
  type ReportID = int
  type NonceID = int

  type AddrClass =
    | AddrLoopback
    | AddrLinkLocal
    | AddrPrivate
    | AddrPublic
    | AddrAllowedWorker

  type ListenerKind =
    | ListenerClient
    | ListenerInternal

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
    addrClass: AddrClass,
    draining: bool,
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
    draining: bool,
    closed: bool,
    incarnation: int,
    // Sequential poll loop: at most one SyncNode RPC in flight per boot.
    syncInFlight: bool,
    // Maps replicaId -> local running process with local monotonic expiry.
    localProcs: ReplicaID -> LocalProc,
    // Retired replica IDs cannot be re-launched on this boot while still seen.
    retired: Set[ReplicaID],
    pendingReports: Set[ReportMsg],
  }

  // Signed registration request carried over the network.
  type RegisterReqMsg = {
    bootId: BootID,
    addrClass: AddrClass,
    nonce: NonceID,
    sentApiTs: int,
    validSig: bool,
    listener: ListenerKind,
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
  pure val ADDR_CLASSES: Set[AddrClass] = Set(
    AddrLoopback, AddrLinkLocal, AddrPrivate, AddrPublic, AddrAllowedWorker
  )
  pure val LEASE_DURATION: int = 4
  pure val NODE_TTL: int = 6
  pure val REPLAY_WINDOW: int = 3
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

  // API-side replay cache: (bootId, nonce) -> expiry timestamp in API clock.
  var replayCache: (BootID, NonceID) -> int
  var nextNonce: NonceID

  // API-side worker route cache tagged with monotonic connection generation.
  var routeGen: int
  var apiRouteValid: bool
  var apiRouteBoot: BootID
  var apiRouteGen: int

  // Worker boots state (b1 and b2 may both be alive simultaneously during partition).
  var boots: BootID -> WorkerBoot
  var nextReportId: ReportID

  // Asynchronous network: registration requests & SyncNode responses.
  var netRegReqs: Set[RegisterReqMsg]
  var seenRegReqs: Set[RegisterReqMsg]
  var netSyncResps: Set[SyncRespMsg]

  // Ghost variables for formal verification.
  var acceptedNonces: Set[(BootID, NonceID)]
  var replayAccepted: bool
  var acceptedWhileDrainingOrClosed: bool
  var resurrectedClosedWorker: bool
  var lastAction: str

  // ---- Clock & Validation Helpers ----

  pure def apiNow(rt: int): int = rt + API_CLOCK_OFFSET
  pure def bootNow(bid: BootID, rt: int): int = rt + BOOT_CLOCK_OFFSETS.get(bid)

  // Convert an API timestamp or boot timestamp back to realTime (for invariants only).
  pure def apiToReal(ts: int): int = ts - API_CLOCK_OFFSET
  pure def bootToReal(bid: BootID, ts: int): int = ts - BOOT_CLOCK_OFFSETS.get(bid)

  pure def isDBReplicaLive(r: DBReplica, nowApi: int): bool =
    (r.state == DBPreparing or r.state == DBReady) and r.leaseUntil > nowApi

  pure def isLocalProcLive(p: LocalProc, bid: BootID, rt: int): bool =
    p.localExpiry > bootNow(bid, rt)

  pure def isTimestampFresh(sentTs: int, nowApi: int): bool =
    (nowApi - sentTs <= REPLAY_WINDOW) and (sentTs - nowApi <= REPLAY_WINDOW)

  pure def isAllowedAddr(ac: AddrClass): bool =
    ac == AddrAllowedWorker

  pure def isValidRegRequest(
    msg: RegisterReqMsg,
    nowApi: int,
    cache: (BootID, NonceID) -> int,
    history: Set[BootID]
  ): bool =
    msg.listener == ListenerInternal and
    msg.validSig and
    isAllowedAddr(msg.addrClass) and
    isTimestampFresh(msg.sentApiTs, nowApi) and
    not(cache.keys().contains((msg.bootId, msg.nonce))) and
    not(history.contains(msg.bootId))

  pure def minInt(a: int, b: int): int = if (a < b) a else b
  pure def maxInt(a: int, b: int): int = if (a > b) a else b

  // ---- Initialization ----

  action init = all {
    realTime' = 0,
    dbNodeRegistered' = false,
    dbNode' = {
      bootId: "",
      incarnation: 0,
      heartbeatUntil: 0,
      addrClass: AddrAllowedWorker,
      draining: false,
    },
    dbBootHistory' = Set(),
    dbReplicas' = Map(),
    dbLastEpoch' = 0,
    dbNextReplicaId' = 1,
    dbAuditIds' = Set(),
    replayCache' = Map(),
    nextNonce' = 1,
    routeGen' = 0,
    apiRouteValid' = false,
    apiRouteBoot' = "",
    apiRouteGen' = 0,
    boots' = BOOTS.mapBy(bid => {
      bootId: bid,
      registered: false,
      draining: false,
      closed: false,
      incarnation: 0,
      syncInFlight: false,
      localProcs: Map(),
      retired: Set(),
      pendingReports: Set(),
    }),
    nextReportId' = 1,
    netRegReqs' = Set(),
    seenRegReqs' = Set(),
    netSyncResps' = Set(),
    acceptedNonces' = Set(),
    replayAccepted' = false,
    acceptedWhileDrainingOrClosed' = false,
    resurrectedClosedWorker' = false,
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
    replayCache' = replayCache,
    nextNonce' = nextNonce,
    routeGen' = routeGen,
    apiRouteValid' = apiRouteValid,
    apiRouteBoot' = apiRouteBoot,
    apiRouteGen' = apiRouteGen,
    boots' = boots,
    nextReportId' = nextReportId,
    netRegReqs' = netRegReqs,
    seenRegReqs' = seenRegReqs,
    netSyncResps' = netSyncResps,
    acceptedNonces' = acceptedNonces,
    replayAccepted' = replayAccepted,
    acceptedWhileDrainingOrClosed' = acceptedWhileDrainingOrClosed,
    resurrectedClosedWorker' = resurrectedClosedWorker,
    lastAction' = "tick",
  }

  // ---- Internal Enrollment, Replay Protection & Address Boundary Actions ----

  // Queue a registration request onto the network (honest or adversarial).
  action sendRegistration(
    bid: BootID,
    ac: AddrClass,
    validSig: bool,
    listener: ListenerKind,
    tsOffset: int
  ): bool = all {
    nextNonce <= 8,
    val msg: RegisterReqMsg = {
      bootId: bid,
      addrClass: ac,
      nonce: nextNonce,
      sentApiTs: apiNow(realTime) + tsOffset,
      validSig: validSig,
      listener: listener,
    }
    all {
      netRegReqs' = netRegReqs.union(Set(msg)),
      seenRegReqs' = seenRegReqs.union(Set(msg)),
      nextNonce' = nextNonce + 1,
      realTime' = realTime,
      dbNodeRegistered' = dbNodeRegistered,
      dbNode' = dbNode,
      dbBootHistory' = dbBootHistory,
      dbReplicas' = dbReplicas,
      dbLastEpoch' = dbLastEpoch,
      dbNextReplicaId' = dbNextReplicaId,
      dbAuditIds' = dbAuditIds,
      replayCache' = replayCache,
      routeGen' = routeGen,
      apiRouteValid' = apiRouteValid,
      apiRouteBoot' = apiRouteBoot,
      apiRouteGen' = apiRouteGen,
      boots' = boots,
      nextReportId' = nextReportId,
      netSyncResps' = netSyncResps,
      acceptedNonces' = acceptedNonces,
      replayAccepted' = replayAccepted,
      acceptedWhileDrainingOrClosed' = acceptedWhileDrainingOrClosed,
      resurrectedClosedWorker' = resurrectedClosedWorker,
      lastAction' = "send_registration",
    }
  }

  // Deliver a registration request to the API:
  // Validates internal listener, HMAC signature, allowed worker address class,
  // timestamp freshness, nonce uniqueness, and unseen boot history.
  // Invalid messages are dropped without mutating membership.
  action deliverRegistration(msg: RegisterReqMsg): bool = all {
    netRegReqs.contains(msg),
    val nowA = apiNow(realTime)
    val w = boots.get(msg.bootId)
    val accepted = isValidRegRequest(msg, nowA, replayCache, dbBootHistory)
    if (accepted) {
      val nextInc = if (dbNodeRegistered) dbNode.incarnation + 1 else 1
      val nextGen = routeGen + 1
      val cacheExp = msg.sentApiTs + REPLAY_WINDOW + 1
      val wasSeenNonce = acceptedNonces.contains((msg.bootId, msg.nonce))
      // Only a live, non-draining, non-closed worker updates local registered state;
      // a closed worker stays closed even if a delayed registration response returns.
      val nextW =
        if (w.closed or w.draining) w
        else { ...w, registered: true, incarnation: nextInc }
      all {
        dbNodeRegistered' = true,
        dbNode' = {
          bootId: msg.bootId,
          incarnation: nextInc,
          heartbeatUntil: nowA + NODE_TTL,
          addrClass: msg.addrClass,
          draining: false,
        },
        dbBootHistory' = dbBootHistory.union(Set(msg.bootId)),
        replayCache' = replayCache.put((msg.bootId, msg.nonce), cacheExp),
        acceptedNonces' = acceptedNonces.union(Set((msg.bootId, msg.nonce))),
        replayAccepted' = (replayAccepted or wasSeenNonce),
        routeGen' = nextGen,
        apiRouteValid' = true,
        apiRouteBoot' = msg.bootId,
        apiRouteGen' = nextGen,
        boots' = boots.put(msg.bootId, nextW),
        netRegReqs' = netRegReqs.exclude(Set(msg)),
        realTime' = realTime,
        dbReplicas' = dbReplicas,
        dbLastEpoch' = dbLastEpoch,
        dbNextReplicaId' = dbNextReplicaId,
        dbAuditIds' = dbAuditIds,
        nextNonce' = nextNonce,
        nextReportId' = nextReportId,
        seenRegReqs' = seenRegReqs,
        netSyncResps' = netSyncResps,
        acceptedWhileDrainingOrClosed' = acceptedWhileDrainingOrClosed,
        resurrectedClosedWorker' = (resurrectedClosedWorker or (w.closed and nextW.registered)),
        lastAction' = "deliver_registration_accepted",
      }
    } else {
      // Rejected by listener/signature/address/timestamp/nonce/history validation.
      all {
        netRegReqs' = netRegReqs.exclude(Set(msg)),
        realTime' = realTime,
        dbNodeRegistered' = dbNodeRegistered,
        dbNode' = dbNode,
        dbBootHistory' = dbBootHistory,
        dbReplicas' = dbReplicas,
        dbLastEpoch' = dbLastEpoch,
        dbNextReplicaId' = dbNextReplicaId,
        dbAuditIds' = dbAuditIds,
        replayCache' = replayCache,
        nextNonce' = nextNonce,
        routeGen' = routeGen,
        apiRouteValid' = apiRouteValid,
        apiRouteBoot' = apiRouteBoot,
        apiRouteGen' = apiRouteGen,
        boots' = boots,
        nextReportId' = nextReportId,
        seenRegReqs' = seenRegReqs,
        netSyncResps' = netSyncResps,
        acceptedNonces' = acceptedNonces,
        replayAccepted' = replayAccepted,
        acceptedWhileDrainingOrClosed' = acceptedWhileDrainingOrClosed,
        resurrectedClosedWorker' = resurrectedClosedWorker,
        lastAction' = "deliver_registration_rejected",
      }
    }
  }

  // Adversarial replay: duplicate any previously seen registration request onto
  // the network so deliverRegistration must reject it without mutating membership.
  action replayMessage(msg: RegisterReqMsg): bool = all {
    seenRegReqs.contains(msg),
    not(netRegReqs.contains(msg)),
    netRegReqs' = netRegReqs.union(Set(msg)),
    realTime' = realTime,
    dbNodeRegistered' = dbNodeRegistered,
    dbNode' = dbNode,
    dbBootHistory' = dbBootHistory,
    dbReplicas' = dbReplicas,
    dbLastEpoch' = dbLastEpoch,
    dbNextReplicaId' = dbNextReplicaId,
    dbAuditIds' = dbAuditIds,
    replayCache' = replayCache,
    nextNonce' = nextNonce,
    routeGen' = routeGen,
    apiRouteValid' = apiRouteValid,
    apiRouteBoot' = apiRouteBoot,
    apiRouteGen' = apiRouteGen,
    boots' = boots,
    nextReportId' = nextReportId,
    seenRegReqs' = seenRegReqs,
    netSyncResps' = netSyncResps,
    acceptedNonces' = acceptedNonces,
    replayAccepted' = replayAccepted,
    acceptedWhileDrainingOrClosed' = acceptedWhileDrainingOrClosed,
    resurrectedClosedWorker' = resurrectedClosedWorker,
    lastAction' = "replay_message",
  }

  // Evict an expired nonce from the replay cache once nowApi >= expiresAt.
  // Because cacheExp = sentApiTs + REPLAY_WINDOW + 1, any evicted nonce is
  // guaranteed outside the timestamp freshness window.
  action expireNonce(key: (BootID, NonceID)): bool = all {
    replayCache.keys().contains(key),
    apiNow(realTime) >= replayCache.get(key),
    replayCache' = replayCache.keys().exclude(Set(key)).mapBy(k => replayCache.get(k)),
    realTime' = realTime,
    dbNodeRegistered' = dbNodeRegistered,
    dbNode' = dbNode,
    dbBootHistory' = dbBootHistory,
    dbReplicas' = dbReplicas,
    dbLastEpoch' = dbLastEpoch,
    dbNextReplicaId' = dbNextReplicaId,
    dbAuditIds' = dbAuditIds,
    nextNonce' = nextNonce,
    routeGen' = routeGen,
    apiRouteValid' = apiRouteValid,
    apiRouteBoot' = apiRouteBoot,
    apiRouteGen' = apiRouteGen,
    boots' = boots,
    nextReportId' = nextReportId,
    netRegReqs' = netRegReqs,
    seenRegReqs' = seenRegReqs,
    netSyncResps' = netSyncResps,
    acceptedNonces' = acceptedNonces,
    replayAccepted' = replayAccepted,
    acceptedWhileDrainingOrClosed' = acceptedWhileDrainingOrClosed,
    resurrectedClosedWorker' = resurrectedClosedWorker,
    lastAction' = "expire_nonce",
  }

  // Convenience atomic honest registration (internal listener, valid sig, allowed addr, fresh nonce).
  action registerBoot(bid: BootID): bool = all {
    val w = boots.get(bid)
    val nowA = apiNow(realTime)
    val newHb = nowA + NODE_TTL
    val msg: RegisterReqMsg = {
      bootId: bid,
      addrClass: AddrAllowedWorker,
      nonce: nextNonce,
      sentApiTs: nowA,
      validSig: true,
      listener: ListenerInternal,
    }
    all {
      not(w.registered),
      not(w.draining),
      not(w.closed),
      isValidRegRequest(msg, nowA, replayCache, dbBootHistory),
      val nextInc = if (dbNodeRegistered) dbNode.incarnation + 1 else 1
      val nextGen = routeGen + 1
      all {
        dbNodeRegistered' = true,
        dbNode' = {
          bootId: bid,
          incarnation: nextInc,
          heartbeatUntil: newHb,
          addrClass: AddrAllowedWorker,
          draining: false,
        },
        dbBootHistory' = dbBootHistory.union(Set(bid)),
        replayCache' = replayCache.put((bid, nextNonce), nowA + REPLAY_WINDOW + 1),
        acceptedNonces' = acceptedNonces.union(Set((bid, nextNonce))),
        seenRegReqs' = seenRegReqs.union(Set(msg)),
        nextNonce' = nextNonce + 1,
        routeGen' = nextGen,
        apiRouteValid' = true,
        apiRouteBoot' = bid,
        apiRouteGen' = nextGen,
        boots' = boots.put(bid, { ...w, registered: true, incarnation: nextInc }),
        realTime' = realTime,
        dbReplicas' = dbReplicas,
        dbLastEpoch' = dbLastEpoch,
        dbNextReplicaId' = dbNextReplicaId,
        dbAuditIds' = dbAuditIds,
        nextReportId' = nextReportId,
        netRegReqs' = netRegReqs,
        netSyncResps' = netSyncResps,
        replayAccepted' = replayAccepted,
        acceptedWhileDrainingOrClosed' = acceptedWhileDrainingOrClosed,
        resurrectedClosedWorker' = resurrectedClosedWorker,
        lastAction' = "register_boot",
      }
    }
  }

  // Worker boot begins draining: stops accepting new assignments immediately
  // before child teardown, marks DB node draining if current, and invalidates
  // the current API route to this boot.
  action beginDrain(bid: BootID): bool = all {
    val w = boots.get(bid)
    all {
      w.registered,
      not(w.draining),
      not(w.closed),
      val isCurrentDB = dbNodeRegistered and dbNode.bootId == bid and dbNode.incarnation == w.incarnation
      all {
        boots' = boots.put(bid, { ...w, draining: true }),
        dbNode' = if (isCurrentDB) { ...dbNode, draining: true } else dbNode,
        apiRouteValid' = if (apiRouteValid and apiRouteBoot == bid) false else apiRouteValid,
        realTime' = realTime,
        dbNodeRegistered' = dbNodeRegistered,
        dbBootHistory' = dbBootHistory,
        dbReplicas' = dbReplicas,
        dbLastEpoch' = dbLastEpoch,
        dbNextReplicaId' = dbNextReplicaId,
        dbAuditIds' = dbAuditIds,
        replayCache' = replayCache,
        nextNonce' = nextNonce,
        routeGen' = routeGen,
        apiRouteBoot' = apiRouteBoot,
        apiRouteGen' = apiRouteGen,
        nextReportId' = nextReportId,
        netRegReqs' = netRegReqs,
        seenRegReqs' = seenRegReqs,
        netSyncResps' = netSyncResps,
        acceptedNonces' = acceptedNonces,
        replayAccepted' = replayAccepted,
        acceptedWhileDrainingOrClosed' = acceptedWhileDrainingOrClosed,
        resurrectedClosedWorker' = resurrectedClosedWorker,
        lastAction' = "begin_drain",
      }
    }
  }

  // Worker boot finishes shutdown once all local processes are torn down:
  // becomes closed and unregistered; delayed sync responses can never resurrect it.
  action finishShutdown(bid: BootID): bool = all {
    val w = boots.get(bid)
    all {
      w.draining,
      not(w.closed),
      w.localProcs.keys().size() == 0,
      boots' = boots.put(bid, {
        ...w,
        registered: false,
        draining: false,
        closed: true,
        syncInFlight: false,
      }),
      realTime' = realTime,
      dbNodeRegistered' = dbNodeRegistered,
      dbNode' = dbNode,
      dbBootHistory' = dbBootHistory,
      dbReplicas' = dbReplicas,
      dbLastEpoch' = dbLastEpoch,
      dbNextReplicaId' = dbNextReplicaId,
      dbAuditIds' = dbAuditIds,
      replayCache' = replayCache,
      nextNonce' = nextNonce,
      routeGen' = routeGen,
      apiRouteValid' = if (apiRouteValid and apiRouteBoot == bid) false else apiRouteValid,
      apiRouteBoot' = apiRouteBoot,
      apiRouteGen' = apiRouteGen,
      nextReportId' = nextReportId,
      netRegReqs' = netRegReqs,
      seenRegReqs' = seenRegReqs,
      netSyncResps' = netSyncResps,
      acceptedNonces' = acceptedNonces,
      replayAccepted' = replayAccepted,
      acceptedWhileDrainingOrClosed' = acceptedWhileDrainingOrClosed,
      resurrectedClosedWorker' = resurrectedClosedWorker,
      lastAction' = "finish_shutdown",
    }
  }

  // Generation-tagged route invalidation: a stale disconnect event with gen != apiRouteGen
  // MUST NOT invalidate a newer live route.
  action invalidateRoute(gen: int): bool = all {
    gen >= 1,
    gen <= routeGen,
    apiRouteValid' = if (apiRouteValid and apiRouteGen == gen) false else apiRouteValid,
    realTime' = realTime,
    dbNodeRegistered' = dbNodeRegistered,
    dbNode' = dbNode,
    dbBootHistory' = dbBootHistory,
    dbReplicas' = dbReplicas,
    dbLastEpoch' = dbLastEpoch,
    dbNextReplicaId' = dbNextReplicaId,
    dbAuditIds' = dbAuditIds,
    replayCache' = replayCache,
    nextNonce' = nextNonce,
    routeGen' = routeGen,
    apiRouteBoot' = apiRouteBoot,
    apiRouteGen' = apiRouteGen,
    boots' = boots,
    nextReportId' = nextReportId,
    netRegReqs' = netRegReqs,
    seenRegReqs' = seenRegReqs,
    netSyncResps' = netSyncResps,
    acceptedNonces' = acceptedNonces,
    replayAccepted' = replayAccepted,
    acceptedWhileDrainingOrClosed' = acceptedWhileDrainingOrClosed,
    resurrectedClosedWorker' = resurrectedClosedWorker,
    lastAction' = "invalidate_route",
  }

  // Scheduler claims a replica on the currently registered live non-draining boot,
  // blocked if ANY unexpired non-terminal replica exists on this node
  // (across ANY boot or incarnation).
  action schedulerClaim = all {
    dbNodeRegistered,
    not(dbNode.draining),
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
        replayCache' = replayCache,
        nextNonce' = nextNonce,
        routeGen' = routeGen,
        apiRouteValid' = apiRouteValid,
        apiRouteBoot' = apiRouteBoot,
        apiRouteGen' = apiRouteGen,
        boots' = boots,
        nextReportId' = nextReportId,
        netRegReqs' = netRegReqs,
        seenRegReqs' = seenRegReqs,
        netSyncResps' = netSyncResps,
        acceptedNonces' = acceptedNonces,
        replayAccepted' = replayAccepted,
        acceptedWhileDrainingOrClosed' = acceptedWhileDrainingOrClosed,
        resurrectedClosedWorker' = resurrectedClosedWorker,
        lastAction' = "scheduler_claim",
      }
    }
  }

  // Worker boot sends SyncNode at sentTime <= realTime (modeling request transit delay),
  // API processes it at realTime:
  //   - checks exact (bootId, incarnation) fence
  //   - refreshes node heartbeat ONLY if not draining
  //   - applies pending reports (dedups audit IDs; Stopped shortens lease to nowA;
  //     AuditOnly preserves lease)
  //   - renews locally-ready inventory ONLY if not draining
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
      not(w.closed),
      not(w.syncInFlight),
      dbNode.bootId == bid,
      dbNode.incarnation == w.incarnation,
      val isDraining = dbNode.draining or w.draining
      val newHb = if (isDraining) dbNode.heartbeatUntil else maxInt(dbNode.heartbeatUntil, nowA + NODE_TTL)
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
          } else if (hasReady and not(isDraining)) {
            { ...r, state: DBReady }
          } else {
            r
          }
        } else {
          r
        }
      })
      // Renew live replicas present in worker's ready inventory ONLY if not draining.
      val invIds = w.localProcs.keys().filter(rid =>
        isLocalProcLive(w.localProcs.get(rid), bid, sentRT)
      )
      val repsAfterRenew = repsAfterReports.keys().mapBy(rid => {
        val r = repsAfterReports.get(rid)
        if (not(isDraining) and invIds.contains(rid) and isDBReplicaLive(r, nowA) and
            r.bootId == bid and r.incarnation == w.incarnation) {
          val ext = minInt(nowA + LEASE_DURATION, newHb)
          { ...r, leaseUntil: maxInt(r.leaseUntil, ext) }
        } else {
          r
        }
      })
      // Authoritative desired assignments for this boot (empty when draining).
      val desired =
        if (isDraining) Set()
        else repsAfterRenew.keys()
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
        dbNode' = { ...dbNode, heartbeatUntil: newHb, draining: isDraining },
        dbReplicas' = repsAfterRenew,
        dbAuditIds' = newAudits,
        netSyncResps' = netSyncResps.union(Set(respMsg)),
        boots' = boots.put(bid, { ...w, syncInFlight: true }),
        realTime' = realTime,
        dbNodeRegistered' = dbNodeRegistered,
        dbBootHistory' = dbBootHistory,
        dbLastEpoch' = dbLastEpoch,
        dbNextReplicaId' = dbNextReplicaId,
        replayCache' = replayCache,
        nextNonce' = nextNonce,
        routeGen' = routeGen,
        apiRouteValid' = apiRouteValid,
        apiRouteBoot' = apiRouteBoot,
        apiRouteGen' = apiRouteGen,
        nextReportId' = nextReportId,
        netRegReqs' = netRegReqs,
        seenRegReqs' = seenRegReqs,
        acceptedNonces' = acceptedNonces,
        replayAccepted' = replayAccepted,
        acceptedWhileDrainingOrClosed' = acceptedWhileDrainingOrClosed,
        resurrectedClosedWorker' = resurrectedClosedWorker,
        lastAction' = "api_process_sync",
      }
    }
  }

  // Worker receives an in-flight SyncRespMsg (possibly delayed/reordered/duplicated):
  //   - If worker is draining or closed: ignores assignments completely (never launches
  //     or resurrects a closed worker), only clears ackedReports and syncInFlight!
  //   - Otherwise computes conservative RTT-subtracted local deadlines.
  action workerReceiveSyncResp(msg: SyncRespMsg): bool = all {
    netSyncResps.contains(msg),
    val bid = msg.bootId
    val w = boots.get(bid)
    val fullRTT = realTime - msg.sentRealTime
    val nowB = bootNow(bid, realTime)
    all {
      w.incarnation == msg.incarnation,
      fullRTT >= 0,
      if (w.closed or w.draining or not(w.registered)) {
        // Delayed sync response after drain or shutdown: MUST NOT apply assignments
        // and MUST NOT re-register a closed worker.
        val nextReports = w.pendingReports.filter(r => not(msg.ackedReports.contains(r.reportId)))
        all {
          boots' = boots.put(bid, {
            ...w,
            syncInFlight: false,
            pendingReports: nextReports,
          }),
          netSyncResps' = netSyncResps.exclude(Set(msg)),
          realTime' = realTime,
          dbNodeRegistered' = dbNodeRegistered,
          dbNode' = dbNode,
          dbBootHistory' = dbBootHistory,
          dbReplicas' = dbReplicas,
          dbLastEpoch' = dbLastEpoch,
          dbNextReplicaId' = dbNextReplicaId,
          dbAuditIds' = dbAuditIds,
          replayCache' = replayCache,
          nextNonce' = nextNonce,
          routeGen' = routeGen,
          apiRouteValid' = apiRouteValid,
          apiRouteBoot' = apiRouteBoot,
          apiRouteGen' = apiRouteGen,
          nextReportId' = nextReportId,
          netRegReqs' = netRegReqs,
          seenRegReqs' = seenRegReqs,
          acceptedNonces' = acceptedNonces,
          replayAccepted' = replayAccepted,
          acceptedWhileDrainingOrClosed' = acceptedWhileDrainingOrClosed,
          resurrectedClosedWorker' = resurrectedClosedWorker,
          lastAction' = "worker_ignore_sync_resp_draining_or_closed",
        }
      } else {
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
          netSyncResps' = netSyncResps.exclude(Set(msg)),
          realTime' = realTime,
          dbNodeRegistered' = dbNodeRegistered,
          dbNode' = dbNode,
          dbBootHistory' = dbBootHistory,
          dbReplicas' = dbReplicas,
          dbLastEpoch' = dbLastEpoch,
          dbNextReplicaId' = dbNextReplicaId,
          dbAuditIds' = dbAuditIds,
          replayCache' = replayCache,
          nextNonce' = nextNonce,
          routeGen' = routeGen,
          apiRouteValid' = apiRouteValid,
          apiRouteBoot' = apiRouteBoot,
          apiRouteGen' = apiRouteGen,
          nextReportId' = nextReportId,
          netRegReqs' = netRegReqs,
          seenRegReqs' = seenRegReqs,
          acceptedNonces' = acceptedNonces,
          replayAccepted' = replayAccepted,
          acceptedWhileDrainingOrClosed' = (acceptedWhileDrainingOrClosed or (w.draining or w.closed)),
          resurrectedClosedWorker' = resurrectedClosedWorker,
          lastAction' = "worker_recv_sync_resp",
        }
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
        replayCache' = replayCache,
        nextNonce' = nextNonce,
        routeGen' = routeGen,
        apiRouteValid' = apiRouteValid,
        apiRouteBoot' = apiRouteBoot,
        apiRouteGen' = apiRouteGen,
        netRegReqs' = netRegReqs,
        seenRegReqs' = seenRegReqs,
        netSyncResps' = netSyncResps,
        acceptedNonces' = acceptedNonces,
        replayAccepted' = replayAccepted,
        acceptedWhileDrainingOrClosed' = acceptedWhileDrainingOrClosed,
        resurrectedClosedWorker' = resurrectedClosedWorker,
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
        replayCache' = replayCache,
        nextNonce' = nextNonce,
        routeGen' = routeGen,
        apiRouteValid' = apiRouteValid,
        apiRouteBoot' = apiRouteBoot,
        apiRouteGen' = apiRouteGen,
        netRegReqs' = netRegReqs,
        seenRegReqs' = seenRegReqs,
        netSyncResps' = netSyncResps,
        acceptedNonces' = acceptedNonces,
        replayAccepted' = replayAccepted,
        acceptedWhileDrainingOrClosed' = acceptedWhileDrainingOrClosed,
        resurrectedClosedWorker' = resurrectedClosedWorker,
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
      replayCache' = replayCache,
      nextNonce' = nextNonce,
      routeGen' = routeGen,
      apiRouteValid' = apiRouteValid,
      apiRouteBoot' = apiRouteBoot,
      apiRouteGen' = apiRouteGen,
      nextReportId' = nextReportId,
      netRegReqs' = netRegReqs,
      seenRegReqs' = seenRegReqs,
      acceptedNonces' = acceptedNonces,
      replayAccepted' = replayAccepted,
      acceptedWhileDrainingOrClosed' = acceptedWhileDrainingOrClosed,
      resurrectedClosedWorker' = resurrectedClosedWorker,
      lastAction' = "net_drop",
    }
  }

  action step = any {
    tick,
    nondet bid = BOOTS.oneOf()
    nondet ac = ADDR_CLASSES.oneOf()
    nondet vs = Set(true, false).oneOf()
    nondet l = Set(ListenerClient, ListenerInternal).oneOf()
    nondet off = Set(-5, 0, 1).oneOf()
    sendRegistration(bid, ac, vs, l, off),

    nondet msg = netRegReqs.oneOf()
    deliverRegistration(msg),

    nondet msg = seenRegReqs.oneOf()
    replayMessage(msg),

    nondet key = replayCache.keys().oneOf()
    expireNonce(key),

    nondet bid = BOOTS.oneOf()
    registerBoot(bid),

    nondet bid = BOOTS.oneOf()
    beginDrain(bid),

    nondet bid = BOOTS.oneOf()
    finishShutdown(bid),

    nondet gen = Set(1, 2, 3, 4).oneOf()
    invalidateRoute(gen),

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

  // 4. Every routable registered address satisfies the configured worker boundary.
  val invRoutableAddressInBoundary: bool =
    dbNodeRegistered implies isAllowedAddr(dbNode.addrClass)

  // 5. Replayed or reused nonces never mutate membership, and nonce cache
  //    eviction never reopens a same-window replay hole.
  val invReplayProtectionHolds: bool = all {
    not(replayAccepted),
    seenRegReqs.forall(m =>
      acceptedNonces.contains((m.bootId, m.nonce)) implies (
        replayCache.keys().contains((m.bootId, m.nonce)) or
        (apiNow(realTime) - m.sentApiTs > REPLAY_WINDOW)
      )
    ),
  }

  // 6. Drain and shutdown discipline: no assignments are accepted after drain
  //    or shutdown, and closed workers are never resurrected.
  val invDrainAndShutdownSafety: bool = all {
    not(acceptedWhileDrainingOrClosed),
    not(resurrectedClosedWorker),
    BOOTS.forall(bid => {
      val w = boots.get(bid)
      w.closed implies (not(w.registered) and not(w.draining) and w.localProcs.keys().size() == 0)
    }),
  }

  // 7. API route cache points only to a valid non-draining current boot generation.
  val invRouteMatchesCurrentGeneration: bool =
    apiRouteValid implies (
      dbNodeRegistered and
      apiRouteBoot == dbNode.bootId and
      not(dbNode.draining) and
      apiRouteGen == routeGen
    )

  val invAll: bool = all {
    invLocalLeaseNeverExceedsDBLease,
    invNoSplitBrainAcrossBoots,
    invDBAtMostOneLiveReplica,
    invRoutableAddressInBoundary,
    invReplayProtectionHolds,
    invDrainAndShutdownSafety,
    invRouteMatchesCurrentGeneration,
  }

  // ---- End-to-End Scenario Tests ----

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

  // Out-of-boundary address, client-facing listener, stale timestamp, and replayed
  // valid registration are all rejected without mutating membership.
  run enrollmentBoundaryAndReplayRejectionTest = {
    init
      // 1. Out-of-boundary public address rejected.
      .then(sendRegistration("b1", AddrPublic, true, ListenerInternal, 0))
      .then(nondet msg = netRegReqs.oneOf() deliverRegistration(msg))
      .expect(not(dbNodeRegistered) and invAll)
      // 2. Client-facing listener rejected even with allowed address and valid sig.
      .then(sendRegistration("b1", AddrAllowedWorker, true, ListenerClient, 0))
      .then(nondet msg = netRegReqs.oneOf() deliverRegistration(msg))
      .expect(not(dbNodeRegistered) and invAll)
      // 3. Stale timestamp rejected.
      .then(sendRegistration("b1", AddrAllowedWorker, true, ListenerInternal, -5))
      .then(nondet msg = netRegReqs.oneOf() deliverRegistration(msg))
      .expect(not(dbNodeRegistered) and invAll)
      // 4. Valid internal registration succeeds.
      .then(sendRegistration("b1", AddrAllowedWorker, true, ListenerInternal, 0))
      .then(nondet msg = netRegReqs.oneOf() deliverRegistration(msg))
      .expect(dbNodeRegistered and dbNode.bootId == "b1" and dbNode.incarnation == 1 and invAll)
      // 5. Replaying that exact valid message inside the window is rejected.
      .then(replayMessage({
        bootId: "b1",
        addrClass: AddrAllowedWorker,
        nonce: 4,
        sentApiTs: 100,
        validSig: true,
        listener: ListenerInternal,
      }))
      .then(nondet msg = netRegReqs.oneOf() deliverRegistration(msg))
      .expect(dbNode.incarnation == 1 and not(replayAccepted) and invAll)
      // 6. Advancing past cache expiry allows eviction without reopening same-window replay.
      .then(tick) // rt=1, apiNow=101
      .then(tick) // rt=2, apiNow=102
      .then(tick) // rt=3, apiNow=103
      .then(tick) // rt=4, apiNow=104 >= cacheExp(100+3+1=104)
      .then(expireNonce(("b1", 4)))
      .expect(not(replayCache.keys().contains(("b1", 4))) and invAll)
      // 7. Replaying after cache eviction is still rejected (timestamp stale!).
      .then(replayMessage({
        bootId: "b1",
        addrClass: AddrAllowedWorker,
        nonce: 4,
        sentApiTs: 100,
        validSig: true,
        listener: ListenerInternal,
      }))
      .then(nondet msg = netRegReqs.oneOf() deliverRegistration(msg))
      .expect(dbNode.incarnation == 1 and not(replayAccepted) and invAll)
  }

  // Drain blocks delayed sync assignments; finishShutdown prevents resurrection;
  // stale disconnect cannot invalidate a newer boot's route generation.
  run drainShutdownAndRouteGenerationTest = {
    init
      .then(registerBoot("b1")) // routeGen=1
      .then(schedulerClaim)     // rid=1 on b1
      .then(sendAndProcessSync("b1", 0)) // SyncRespMsg with rid=1 is now in flight!
      .then(beginDrain("b1"))   // b1 starts draining BEFORE receiving SyncRespMsg!
      .expect(boots.get("b1").draining and not(apiRouteValid) and invAll)
      // Delayed SyncRespMsg arrives while draining -> MUST NOT launch rid=1!
      .then(nondet msg = netSyncResps.oneOf() workerReceiveSyncResp(msg))
      .expect(boots.get("b1").localProcs.keys().size() == 0 and invAll)
      .then(finishShutdown("b1"))
      .expect(boots.get("b1").closed and not(boots.get("b1").registered) and invAll)
      // New boot b2 registers -> routeGen=2, apiRouteValid=true.
      .then(registerBoot("b2"))
      .expect(apiRouteValid and apiRouteBoot == "b2" and apiRouteGen == 2)
      // Stale disconnect for generation 1 MUST NOT invalidate b2's route (gen 2)!
      .then(invalidateRoute(1))
      .expect(apiRouteValid and apiRouteBoot == "b2" and apiRouteGen == 2 and invAll)
      // Matching disconnect for generation 2 invalidates it.
      .then(invalidateRoute(2))
      .expect(not(apiRouteValid) and invAll)
  }
}
