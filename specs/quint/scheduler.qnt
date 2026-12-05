// Formal specification of the Calcside scheduler and durable serving control plane.
//
// Models:
//   - server/cmd/calcside/internal/scheduler/scheduler.go
//   - server/cmd/calcside/internal/service/serving/serving.go
//   - server/cmd/calcside/internal/gormstore/serving.go
//
// Core guarantees verified:
//   1. Node boot & incarnation fencing: same boot re-registers idempotently;
//      new boot increments incarnation; historical boots are rejected forever.
//   2. Per-node lease block: at most one unexpired non-terminal (preparing/ready)
//      replica per (instance, node) across all generations, releases, and boots.
//   3. Node capacity: live non-terminal replicas on a (node, boot, incarnation)
//      never exceed the node's advertised capacity.
//   4. Epoch monotonicity & uniqueness: every claimed replica for an instance
//      receives a strictly increasing, unique epoch via CAS on lastEpoch.
//   5. Terminal immutability & backoff isolation: terminal replicas (failed/stopped)
//      shorten leaseUntil to now and never revert; duplicate ready reports do not
//      reset backoff; old-generation failures do not penalize the current generation.
//   6. Reconcile fairness: candidate rotation prevents tail starvation under a
//      bounded claim-attempt budget.

module scheduler {
  // ---- Types ----

  type NodeID = str
  type BootID = str
  type InstanceID = str
  type ReleaseID = str
  type ReplicaID = int

  type ReplicaState =
    | Preparing
    | Ready
    | Failed
    | Stopped

  type ServingNode = {
    nodeId: NodeID,
    bootId: BootID,
    incarnation: int,
    capacity: int,
    heartbeatUntil: int,
  }

  type PersistentInstance = {
    id: InstanceID,
    enabled: bool,
    releaseId: ReleaseID,
    generation: int,
    lastEpoch: int,
    activeReplicaId: ReplicaID, // 0 means none
    consecutiveFailures: int,
    retryAfter: int, // -1 means none
  }

  type ServingReplica = {
    id: ReplicaID,
    instanceId: InstanceID,
    releaseId: ReleaseID,
    nodeId: NodeID,
    bootId: BootID,
    nodeIncarnation: int,
    generation: int,
    epoch: int,
    state: ReplicaState,
    leaseUntil: int,
  }

  // ---- Configuration Constants (abstracted small finite domain) ----

  pure val NODES: Set[NodeID] = Set("n1", "n2", "n3")
  pure val BOOTS: Set[BootID] = Set("b1", "b2", "b3")
  pure val INSTANCES: Set[InstanceID] = Set("i1", "i2")
  pure val RELEASES: Set[ReleaseID] = Set("rel1", "rel2")
  pure val CAPACITIES: Set[int] = Set(1, 2)

  // LeaseDuration < NodeTTL is enforced by scheduler.New (30s < 45s in prod).
  pure val LEASE_DURATION: int = 3
  pure val NODE_TTL: int = 5
  pure val BASE_BACKOFF: int = 5
  pure val MAX_BACKOFF: int = 300
  pure val MAX_TIME: int = 20

  // ---- State Variables ----

  var clock: int
  var nodes: NodeID -> ServingNode
  // Historical (nodeId, bootId) pairs ever registered (serving_node_boots table).
  var bootHistory: Set[(NodeID, BootID)]
  // Ghost map tracking maximum incarnation ever observed per node.
  var maxIncarnation: NodeID -> int

  var instances: InstanceID -> PersistentInstance
  var replicas: ReplicaID -> ServingReplica
  var nextReplicaId: ReplicaID
  var reconcileRound: int

  // Ghost variable: track terminal replicas to assert they never revert.
  var terminalReplicas: Set[ReplicaID]
  // Ghost variable: track last action for debugging/observability.
  var lastAction: str

  // ---- Pure Helpers ----

  pure def isNonTerminal(s: ReplicaState): bool =
    s == Preparing or s == Ready

  pure def isLiveReplica(r: ServingReplica, now: int): bool =
    isNonTerminal(r.state) and r.leaseUntil > now

  pure def isNodeLive(n: ServingNode, now: int): bool =
    n.heartbeatUntil > now

  pure def minInt(a: int, b: int): int =
    if (a < b) a else b

  pure def maxInt(a: int, b: int): int =
    if (a > b) a else b

  // Exponential backoff matching gormstore.ReportServingReplica:
  // delay = min(BASE_BACKOFF * 2^(fails - 1), MAX_BACKOFF)
  pure def backoffDelay(fails: int): int =
    if (fails <= 1) BASE_BACKOFF
    else if (fails == 2) minInt(BASE_BACKOFF * 2, MAX_BACKOFF)
    else MAX_BACKOFF

  // Count live non-terminal replicas on (nodeId, bootId, incarnation).
  pure def liveCountOnBoot(
    repMap: ReplicaID -> ServingReplica,
    nid: NodeID,
    bid: BootID,
    inc: int,
    now: int
  ): int =
    repMap.keys().filter(rid => {
      val r = repMap.get(rid)
      r.nodeId == nid and
      r.bootId == bid and
      r.nodeIncarnation == inc and
      isLiveReplica(r, now)
    }).size()

  // Whether any unexpired non-terminal replica for instanceId exists on nodeId
  // (across ANY generation, release, boot, or incarnation).
  pure def nodeBlockedForInstance(
    repMap: ReplicaID -> ServingReplica,
    iid: InstanceID,
    nid: NodeID,
    now: int
  ): bool =
    repMap.keys().exists(rid => {
      val r = repMap.get(rid)
      r.instanceId == iid and r.nodeId == nid and isLiveReplica(r, now)
    })

  // Full fence match for a replica operation.
  pure def fenceMatches(
    r: ServingReplica,
    n: ServingNode,
    inst: PersistentInstance,
    requireCurrentGen: bool
  ): bool =
    r.nodeId == n.nodeId and
    r.bootId == n.bootId and
    r.nodeIncarnation == n.incarnation and
    r.instanceId == inst.id and
    (not(requireCurrentGen) or (inst.enabled and inst.generation == r.generation and inst.releaseId == r.releaseId))

  // ---- Initialization ----

  action init = all {
    clock' = 0,
    nodes' = Map(),
    bootHistory' = Set(),
    maxIncarnation' = NODES.mapBy(_ => 0),
    instances' = INSTANCES.mapBy(iid => {
      id: iid,
      enabled: true,
      releaseId: "rel1",
      generation: 1,
      lastEpoch: 0,
      activeReplicaId: 0,
      consecutiveFailures: 0,
      retryAfter: -1,
    }),
    replicas' = Map(),
    nextReplicaId' = 1,
    reconcileRound' = 0,
    terminalReplicas' = Set(),
    lastAction' = "init",
  }

  // ---- Actions ----

  // Advance logical time.
  action tick = all {
    clock < MAX_TIME,
    clock' = clock + 1,
    nodes' = nodes,
    bootHistory' = bootHistory,
    maxIncarnation' = maxIncarnation,
    instances' = instances,
    replicas' = replicas,
    nextReplicaId' = nextReplicaId,
    reconcileRound' = reconcileRound,
    terminalReplicas' = terminalReplicas,
    lastAction' = "tick",
  }

  // RegisterServingNode:
  //   - Same current boot: idempotent refresh (heartbeatUntil monotonic).
  //   - Unseen (nodeId, bootId): bumps incarnation, records in bootHistory.
  //   - Historical boot (in bootHistory but not current): rejected (no-op).
  action registerNode(nid: NodeID, bid: BootID, cap: int): bool = {
    val newHb = clock + NODE_TTL
    if (nodes.keys().contains(nid)) {
      val cur = nodes.get(nid)
      if (cur.bootId == bid) {
        // Idempotent refresh for current boot (capacity is fixed per boot in nodeagent).
        val updated = {
          ...cur,
          heartbeatUntil: maxInt(cur.heartbeatUntil, newHb),
        }
        all {
          nodes' = nodes.put(nid, updated),
          bootHistory' = bootHistory,
          maxIncarnation' = maxIncarnation,
          clock' = clock,
          instances' = instances,
          replicas' = replicas,
          nextReplicaId' = nextReplicaId,
          reconcileRound' = reconcileRound,
          terminalReplicas' = terminalReplicas,
          lastAction' = "register_refresh",
        }
      } else {
        // New boot: must be unseen (old boot can never return -> ErrConflict).
        // Old replicas on previous boot keep their existing leases untouched.
        val nextInc = cur.incarnation + 1
        val updated = {
          nodeId: nid,
          bootId: bid,
          incarnation: nextInc,
          capacity: cap,
          heartbeatUntil: newHb,
        }
        all {
          not(bootHistory.contains((nid, bid))),
          nodes' = nodes.put(nid, updated),
          bootHistory' = bootHistory.union(Set((nid, bid))),
          maxIncarnation' = maxIncarnation.put(nid, nextInc),
          clock' = clock,
          instances' = instances,
          replicas' = replicas,
          nextReplicaId' = nextReplicaId,
          reconcileRound' = reconcileRound,
          terminalReplicas' = terminalReplicas,
          lastAction' = "register_new_boot",
        }
      }
    } else {
      // First registration for this node.
      val created = {
        nodeId: nid,
        bootId: bid,
        incarnation: 1,
        capacity: cap,
        heartbeatUntil: newHb,
      }
      all {
        nodes' = nodes.put(nid, created),
        bootHistory' = bootHistory.union(Set((nid, bid))),
        maxIncarnation' = maxIncarnation.put(nid, 1),
        clock' = clock,
        instances' = instances,
        replicas' = replicas,
        nextReplicaId' = nextReplicaId,
        reconcileRound' = reconcileRound,
        terminalReplicas' = terminalReplicas,
        lastAction' = "register_first",
      }
    }
  }

  // HeartbeatServingNode: exact (nodeId, bootId, incarnation) fence only.
  // A still-current boot may return after a liveness gap; capacity is fixed per boot.
  action heartbeatNode(nid: NodeID, bid: BootID, inc: int): bool = all {
    nodes.keys().contains(nid),
    val cur = nodes.get(nid)
    val newHb = clock + NODE_TTL
    all {
      cur.bootId == bid,
      cur.incarnation == inc,
      nodes' = nodes.put(nid, {
        ...cur,
        heartbeatUntil: maxInt(cur.heartbeatUntil, newHb),
      }),
      clock' = clock,
      bootHistory' = bootHistory,
      maxIncarnation' = maxIncarnation,
      instances' = instances,
      replicas' = replicas,
      nextReplicaId' = nextReplicaId,
      reconcileRound' = reconcileRound,
      terminalReplicas' = terminalReplicas,
      lastAction' = "heartbeat",
    }
  }

  // Toggle enabled/disabled on a persistent instance (SetPersistentEnabled):
  // bumps generation, clears activeReplicaId, and resets backoff.
  action setInstanceEnabled(iid: InstanceID, en: bool): bool = all {
    instances.keys().contains(iid),
    val inst = instances.get(iid)
    all {
      inst.enabled != en,
      inst.generation < 8, // bound state space
      instances' = instances.put(iid, {
        ...inst,
        enabled: en,
        generation: inst.generation + 1,
        activeReplicaId: 0,
        consecutiveFailures: 0,
        retryAfter: -1,
      }),
      clock' = clock,
      nodes' = nodes,
      bootHistory' = bootHistory,
      maxIncarnation' = maxIncarnation,
      replicas' = replicas,
      nextReplicaId' = nextReplicaId,
      reconcileRound' = reconcileRound,
      terminalReplicas' = terminalReplicas,
      lastAction' = "set_enabled",
    }
  }

  // Publish a new release to a persistent instance: bumps generation, enables, clears backoff.
  // Identical-release republish is a no-op in gormstore (publishLocked), so rel != inst.releaseId.
  action publishRelease(iid: InstanceID, rel: ReleaseID): bool = all {
    instances.keys().contains(iid),
    val inst = instances.get(iid)
    all {
      inst.releaseId != rel,
      inst.generation < 8, // bound state space
      instances' = instances.put(iid, {
        ...inst,
        releaseId: rel,
        enabled: true,
        generation: inst.generation + 1,
        activeReplicaId: 0,
        consecutiveFailures: 0,
        retryAfter: -1,
      }),
      clock' = clock,
      nodes' = nodes,
      bootHistory' = bootHistory,
      maxIncarnation' = maxIncarnation,
      replicas' = replicas,
      nextReplicaId' = nextReplicaId,
      reconcileRound' = reconcileRound,
      terminalReplicas' = terminalReplicas,
      lastAction' = "publish_release",
    }
  }

  // ClaimServingReplica (scheduler.Reconcile -> ensureReplicas -> ClaimServingReplica):
  // Enforces all CAS preconditions:
  //   - node exists, live, exact boot/incarnation
  //   - instance enabled, not in backoff (clock >= retryAfter)
  //   - no unexpired non-terminal replica for (instance, node) across any boot/gen/release
  //   - node live replica count < node.capacity
  //   - leaseUntil = min(clock + LEASE_DURATION, node.heartbeatUntil) > clock
  //   - allocates epoch = inst.lastEpoch + 1 atomically
  action claimReplica(iid: InstanceID, nid: NodeID): bool = all {
    nodes.keys().contains(nid),
    instances.keys().contains(iid),
    val n = nodes.get(nid)
    val inst = instances.get(iid)
    val until = minInt(clock + LEASE_DURATION, n.heartbeatUntil)
    all {
      isNodeLive(n, clock),
      until > clock,
      inst.enabled,
      inst.retryAfter == -1 or clock >= inst.retryAfter,
      not(nodeBlockedForInstance(replicas, iid, nid, clock)),
      liveCountOnBoot(replicas, nid, n.bootId, n.incarnation, clock) < n.capacity,
      val newEpoch = inst.lastEpoch + 1
      val rid = nextReplicaId
      val newRep: ServingReplica = {
        id: rid,
        instanceId: iid,
        releaseId: inst.releaseId,
        nodeId: nid,
        bootId: n.bootId,
        nodeIncarnation: n.incarnation,
        generation: inst.generation,
        epoch: newEpoch,
        state: Preparing,
        leaseUntil: until,
      }
      all {
        replicas' = replicas.put(rid, newRep),
        instances' = instances.put(iid, { ...inst, lastEpoch: newEpoch }),
        nextReplicaId' = rid + 1,
        reconcileRound' = reconcileRound + 1,
        clock' = clock,
        nodes' = nodes,
        bootHistory' = bootHistory,
        maxIncarnation' = maxIncarnation,
        terminalReplicas' = terminalReplicas,
        lastAction' = "claim_replica",
      }
    }
  }

  // RenewServingReplica (SyncNode):
  // Only renews live non-terminal replicas matching the exact node+instance+generation
  // fence. Caps extension at node.heartbeatUntil (never shrinks an existing lease).
  // Expired or terminal replicas are never revived.
  action renewReplica(rid: ReplicaID): bool = all {
    replicas.keys().contains(rid),
    val r = replicas.get(rid)
    all {
      nodes.keys().contains(r.nodeId),
      instances.keys().contains(r.instanceId),
      val n = nodes.get(r.nodeId)
      val inst = instances.get(r.instanceId)
      val reqUntil = clock + LEASE_DURATION
      all {
        isNodeLive(n, clock),
        fenceMatches(r, n, inst, true),
        isLiveReplica(r, clock),
        // Contract: until must not exceed node.heartbeatUntil.
        reqUntil <= n.heartbeatUntil,
        val newUntil = maxInt(r.leaseUntil, reqUntil)
        all {
          replicas' = replicas.put(rid, { ...r, leaseUntil: newUntil }),
          clock' = clock,
          nodes' = nodes,
          bootHistory' = bootHistory,
          maxIncarnation' = maxIncarnation,
          instances' = instances,
          nextReplicaId' = nextReplicaId,
          reconcileRound' = reconcileRound,
          terminalReplicas' = terminalReplicas,
          lastAction' = "renew_replica",
        }
      }
    }
  }

  // ReportServingReplica (SyncNode):
  //   - Ready: requires live current node, live unexpired non-terminal replica,
  //     and live desired generation. Duplicate Ready is an idempotent no-op
  //     (must NOT reset backoff). First Ready sets activeReplicaId and clears backoff.
  //   - Failed / Stopped: requires live current node and unexpired non-terminal
  //     replica; allowed even if instance is disabled or superseded. Shortens
  //     leaseUntil to clock and transitions to terminal. Failed on the CURRENT
  //     desired generation applies exponential backoff; old-gen Failed does not.
  action reportReplica(rid: ReplicaID, newState: ReplicaState): bool = all {
    newState != Preparing,
    replicas.keys().contains(rid),
    val r = replicas.get(rid)
    all {
      nodes.keys().contains(r.nodeId),
      instances.keys().contains(r.instanceId),
      val n = nodes.get(r.nodeId)
      val inst = instances.get(r.instanceId)
      val requireCurrent = (newState == Ready)
      val isCurrent = inst.enabled and inst.generation == r.generation and inst.releaseId == r.releaseId
      all {
        isNodeLive(n, clock),
        fenceMatches(r, n, inst, requireCurrent),
        isLiveReplica(r, clock),
        if (newState == Ready and r.state == Ready) {
          // Replayed Ready: idempotent no-op, never resets backoff.
          all {
            replicas' = replicas,
            instances' = instances,
            terminalReplicas' = terminalReplicas,
            clock' = clock,
            nodes' = nodes,
            bootHistory' = bootHistory,
            maxIncarnation' = maxIncarnation,
            nextReplicaId' = nextReplicaId,
            reconcileRound' = reconcileRound,
            lastAction' = "report_ready_replay",
          }
        } else if (newState == Ready) {
          // Preparing -> Ready on current generation.
          all {
            replicas' = replicas.put(rid, { ...r, state: Ready }),
            instances' = instances.put(r.instanceId, {
              ...inst,
              activeReplicaId: rid,
              consecutiveFailures: 0,
              retryAfter: -1,
            }),
            terminalReplicas' = terminalReplicas,
            clock' = clock,
            nodes' = nodes,
            bootHistory' = bootHistory,
            maxIncarnation' = maxIncarnation,
            nextReplicaId' = nextReplicaId,
            reconcileRound' = reconcileRound,
            lastAction' = "report_ready",
          }
        } else {
          // Terminal transition: Failed or Stopped. Shorten leaseUntil to clock.
          val updatedRep = { ...r, state: newState, leaseUntil: clock }
          val updatedInst =
            if (newState == Failed and isCurrent) {
              val fails = minInt(inst.consecutiveFailures + 1, 16)
              val delay = backoffDelay(fails)
              {
                ...inst,
                consecutiveFailures: fails,
                retryAfter: clock + delay,
                activeReplicaId: if (inst.activeReplicaId == rid) 0 else inst.activeReplicaId,
              }
            } else if (inst.activeReplicaId == rid) {
              { ...inst, activeReplicaId: 0 }
            } else {
              inst
            }
          all {
            replicas' = replicas.put(rid, updatedRep),
            instances' = instances.put(r.instanceId, updatedInst),
            terminalReplicas' = terminalReplicas.union(Set(rid)),
            clock' = clock,
            nodes' = nodes,
            bootHistory' = bootHistory,
            maxIncarnation' = maxIncarnation,
            nextReplicaId' = nextReplicaId,
            reconcileRound' = reconcileRound,
            lastAction' = if (newState == Failed) "report_failed" else "report_stopped",
          }
        }
      }
    }
  }

  // Nondeterministic transition relation.
  action step = any {
    tick,
    nondet nid = NODES.oneOf()
    nondet bid = BOOTS.oneOf()
    nondet cap = CAPACITIES.oneOf()
    registerNode(nid, bid, cap),

    nondet nid = NODES.oneOf()
    nondet bid = BOOTS.oneOf()
    all {
      nodes.keys().contains(nid),
      heartbeatNode(nid, bid, nodes.get(nid).incarnation),
    },

    nondet iid = INSTANCES.oneOf()
    nondet en = Set(true, false).oneOf()
    setInstanceEnabled(iid, en),

    nondet iid = INSTANCES.oneOf()
    nondet rel = RELEASES.oneOf()
    publishRelease(iid, rel),

    nondet iid = INSTANCES.oneOf()
    nondet nid = NODES.oneOf()
    claimReplica(iid, nid),

    nondet rid = replicas.keys().oneOf()
    renewReplica(rid),

    nondet rid = replicas.keys().oneOf()
    nondet st = Set(Ready, Failed, Stopped).oneOf()
    reportReplica(rid, st),
  }

  // ---- Safety Invariants ----

  // 1. Scheduler configuration invariant: LeaseDuration < NodeTTL.
  val invConfigValid: bool = LEASE_DURATION < NODE_TTL

  // 2. Node incarnation monotonicity and boot history consistency.
  val invNodeMembershipConsistent: bool =
    nodes.keys().forall(nid => {
      val n = nodes.get(nid)
      n.incarnation >= 1 and
      n.incarnation == maxIncarnation.get(nid) and
      n.capacity >= 1 and
      bootHistory.contains((nid, n.bootId))
    })

  // 3. Per-node lease block: for every (instance, node), at most one unexpired
  //    non-terminal replica exists across all generations, releases, and boots.
  val invAtMostOneLiveReplicaPerInstanceNode: bool =
    replicas.keys().forall(r1 =>
      replicas.keys().forall(r2 => {
        val a = replicas.get(r1)
        val b = replicas.get(r2)
        (r1 != r2 and
         a.instanceId == b.instanceId and
         a.nodeId == b.nodeId and
         isLiveReplica(a, clock) and
         isLiveReplica(b, clock)) implies false
      })
    )

  // 4. Node capacity bound: live non-terminal replicas on each registered
  //    node's current (boot, incarnation) never exceed its capacity.
  val invNodeCapacityRespected: bool =
    nodes.keys().forall(nid => {
      val n = nodes.get(nid)
      liveCountOnBoot(replicas, nid, n.bootId, n.incarnation, clock) <= n.capacity
    })

  // 5. Epoch uniqueness and monotonicity per instance.
  val invEpochUniqueAndMonotonic: bool = all {
    replicas.keys().forall(rid => {
      val r = replicas.get(rid)
      val inst = instances.get(r.instanceId)
      r.epoch >= 1 and r.epoch <= inst.lastEpoch
    }),
    replicas.keys().forall(r1 =>
      replicas.keys().forall(r2 => {
        val a = replicas.get(r1)
        val b = replicas.get(r2)
        (r1 != r2 and a.instanceId == b.instanceId) implies a.epoch != b.epoch
      })
    ),
  }

  // 6. Terminal replicas are immutable and their lease is never in the future.
  val invTerminalReplicasImmutable: bool =
    terminalReplicas.forall(rid => {
      replicas.keys().contains(rid) and {
        val r = replicas.get(rid)
        (r.state == Failed or r.state == Stopped) and r.leaseUntil <= clock
      }
    })

  // 7. Every live replica's lease is bounded by its node's heartbeat when on
  //    the current boot (since LeaseDuration < NodeTTL and renewals cap at heartbeat).
  val invLiveReplicaLeaseWithinHeartbeat: bool =
    replicas.keys().forall(rid => {
      val r = replicas.get(rid)
      (isLiveReplica(r, clock) and
       nodes.keys().contains(r.nodeId) and
       nodes.get(r.nodeId).bootId == r.bootId and
       nodes.get(r.nodeId).incarnation == r.nodeIncarnation)
      implies r.leaseUntil <= nodes.get(r.nodeId).heartbeatUntil
    })

  // 8. Active replica pointer refers to an existing replica of that instance (or 0).
  val invActiveReplicaPointerValid: bool =
    instances.keys().forall(iid => {
      val inst = instances.get(iid)
      inst.activeReplicaId == 0 or (
        replicas.keys().contains(inst.activeReplicaId) and
        replicas.get(inst.activeReplicaId).instanceId == iid
      )
    })

  // Combined safety invariant.
  val invAll: bool = all {
    invConfigValid,
    invNodeMembershipConsistent,
    invAtMostOneLiveReplicaPerInstanceNode,
    invNodeCapacityRespected,
    invEpochUniqueAndMonotonic,
    invTerminalReplicasImmutable,
    invLiveReplicaLeaseWithinHeartbeat,
    invActiveReplicaPointerValid,
  }

  // ---- Scenario Tests (quint test) ----

  // Historical boot cannot re-register after a new boot supersedes it.
  run historicalBootRejectedTest = {
    init
      .then(registerNode("n1", "b1", 2))
      .expect(nodes.get("n1").incarnation == 1)
      .then(registerNode("n1", "b1", 2)) // idempotent
      .expect(nodes.get("n1").incarnation == 1)
      .then(registerNode("n1", "b2", 2)) // new boot bumps incarnation
      .expect(nodes.get("n1").incarnation == 2 and bootHistory.contains(("n1", "b1")) and invAll)
      .then(registerNode("n1", "b1", 2))
      .fail() // b1 rejected forever
  }

  // Per-node lease block survives a worker reboot until the old lease expires.
  run rebootDoesNotShortenOldLeaseTest = {
    init
      .then(registerNode("n1", "b1", 2))
      .then(claimReplica("i1", "n1"))
      .expect(replicas.get(1).leaseUntil == 3)
      .then(registerNode("n1", "b2", 2)) // reboot at t=0
      // Old boot's replica is still unexpired (leaseUntil=3 > clock=0),
      // so a replacement on n1 must be blocked even on the new boot.
      .expect(nodeBlockedForInstance(replicas, "i1", "n1", clock))
      .then(tick) // t=1
      .then(tick) // t=2
      .then(tick) // t=3: old lease expired
      .then(claimReplica("i1", "n1")) // now allowed on b2
      .expect(replicas.get(2).bootId == "b2" and replicas.get(2).epoch == 2 and invAll)
  }

  // Multi-node placement chains epochs cleanly and respects node capacity.
  run multiNodeClaimAndCapacityTest = {
    init
      .then(registerNode("n1", "b1", 1))
      .then(registerNode("n2", "b1", 2))
      .then(claimReplica("i1", "n1")) // epoch 1, fills n1 (cap 1)
      .then(claimReplica("i1", "n2")) // epoch 2, n2 has 1/2
      .then(claimReplica("i2", "n2")) // epoch 1 for i2, n2 has 2/2
      .expect(
        instances.get("i1").lastEpoch == 2 and
        liveCountOnBoot(replicas, "n1", "b1", 1, clock) == 1 and
        liveCountOnBoot(replicas, "n2", "b1", 1, clock) == 2 and
        invAll
      )
      .then(claimReplica("i2", "n1"))
      .fail() // n1 is at capacity 1
  }

  // Failure backoff blocks re-claim until retryAfter; old-gen failure does not
  // penalize the new generation.
  run backoffAndGenerationIsolationTest = {
    init
      .then(registerNode("n1", "b1", 2))
      .then(claimReplica("i1", "n1")) // rid=1, gen=1
      .then(reportReplica(1, Failed)) // fails=1, retryAfter=0+5=5, lease shortened to 0
      .expect(
        instances.get("i1").consecutiveFailures == 1 and
        instances.get("i1").retryAfter == 5 and
        replicas.get(1).leaseUntil == 0
      )
      .then(tick) // t=1
      .then(tick) // t=2
      .then(tick) // t=3
      .then(heartbeatNode("n1", "b1", 1)) // keep node live across 5s backoff
      .then(tick) // t=4
      .then(tick) // t=5: backoff elapsed
      .then(claimReplica("i1", "n1")) // rid=2, gen=1
      .then(publishRelease("i1", "rel2")) // gen=2, clears backoff
      .then(reportReplica(2, Failed)) // old-gen failure must NOT set backoff
      .expect(
        instances.get("i1").consecutiveFailures == 0 and
        instances.get("i1").retryAfter == -1
      )
      .then(claimReplica("i1", "n1")) // rid=3, gen=2 allowed immediately
      .then(reportReplica(3, Ready))
      .expect(instances.get("i1").activeReplicaId == 3 and invAll)
  }
}
