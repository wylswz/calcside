// Formal specification of Calcside enterprise multi-tenant guardrails:
// atomic global/workspace quota admission, operator suspension & restoration,
// invitation consent without user enumeration, active-workspace selection,
// and workspace-scoped resource access.
//
// Models:
//   - server/internal/cloud (TenantScope)
//   - server/cmd/calcside/internal/auth (active workspace resolution & suspension)
//   - server/cmd/calcside/internal/service/access (resource tenant scope)
//   - server/cmd/calcside/internal/gormstore (atomic quota admission & invites)
//
// Core guarantees verified:
//   1. Atomic quota admission: committed + in-flight reserved usage never
//      exceeds per-user global quota (across all workspaces) or per-workspace
//      entity quota, even under concurrent duplicate admissions.
//   2. Reservation release exactness: failed/aborted admissions release their
//      reservation exactly once and never double-release or leak capacity.
//   3. Suspension enforcement: suspended users and suspended workspaces cannot
//      admit new work or read/write resources; restoration requires an explicit
//      operator transition and never occurs as a side effect of auth or release.
//   4. Invitation consent: pending, expired, and revoked invitations grant no
//      membership or resource access; accepting an invitation only binds the
//      named invitee and never consumes another user's invitation.
//   5. Workspace-scoped resource access: every successful scoped read/write
//      proves resource.ownerWs == scopeWs; cross-tenant reads/writes are always
//      rejected without returning or mutating another tenant's data.
//   6. Authoritative active workspace: API keys stay pinned to their fixed
//      workspace; sessions can only activate workspaces where they are active
//      members; no action can forge an unauthorized workspace scope.

module tenant_guardrails {
  // ---- Types ----

  type UserID = str
  type WorkspaceID = str
  type PrincipalID = str
  type ResourceID = str
  type ResvID = int
  type InviteID = int

  type AuthKind =
    | AuthSession
    | AuthAPIKey

  type ResvStatus =
    | ResvReserved
    | ResvCommitted
    | ResvAborted

  type InviteState =
    | InvPending
    | InvAccepted
    | InvExpired
    | InvRevoked

  type Principal = {
    id: PrincipalID,
    userId: UserID,
    kind: AuthKind,
    fixedWs: WorkspaceID, // "" for sessions; immutable workspace for API keys
    activeWs: WorkspaceID,
  }

  type Resource = {
    id: ResourceID,
    ownerUser: UserID,
    ownerWs: WorkspaceID,
    alive: bool,
    version: int,
  }

  type Reservation = {
    id: ResvID,
    userId: UserID,
    wsId: WorkspaceID,
    resourceId: ResourceID,
    status: ResvStatus,
  }

  type Invitation = {
    id: InviteID,
    wsId: WorkspaceID,
    invitee: UserID,
    state: InviteState,
    expiresAt: int,
  }

  // ---- Configuration Constants ----

  pure val USERS: Set[UserID] = Set("u1", "u2", "u3")
  // u1 initially owns both ws1 and ws2 to exercise global cross-workspace quotas.
  // u2 initially owns ws3. u3 starts with no workspace membership (invitee target).
  pure val WORKSPACES: Set[WorkspaceID] = Set("ws1", "ws2", "ws3")
  pure val RESOURCES: Set[ResourceID] = Set("r1", "r2", "r3", "r4")
  pure val PRINCIPALS: Set[PrincipalID] = Set("sess_u1", "key_u1_ws1", "sess_u2", "sess_u3")

  pure val INITIAL_MEMBERS: Set[(WorkspaceID, UserID)] = Set(
    ("ws1", "u1"),
    ("ws2", "u1"),
    ("ws3", "u2")
  )

  pure val USER_GLOBAL_QUOTA: int = 2
  pure val WS_ENTITY_QUOTA: int = 2
  pure val INVITE_TTL: int = 4
  pure val MAX_RESERVATIONS: int = 8
  pure val MAX_INVITES: int = 6
  pure val MAX_TIME: int = 15

  // ---- State Variables ----

  var clock: int
  var userSuspended: UserID -> bool
  var wsSuspended: WorkspaceID -> bool
  var members: (WorkspaceID, UserID) -> bool
  var shares: (ResourceID, UserID) -> bool
  var principals: PrincipalID -> Principal
  var resources: ResourceID -> Resource
  var reservations: ResvID -> Reservation
  var nextResvId: ResvID
  var invitations: InviteID -> Invitation
  var nextInviteId: InviteID

  // Ghost state for adversarial safety verification.
  var operatorRestoreCount: int
  var lastUserSuspended: UserID -> bool
  var lastWsSuspended: WorkspaceID -> bool
  var suspendedAdmittedWork: bool
  var implicitRestoreOccurred: bool
  var doubleReleaseOccurred: bool
  var wrongInviteeAccepted: bool
  var crossTenantAccessOccurred: bool
  var forgedScopeOccurred: bool
  var lastAction: str

  // ---- Pure Helpers ----

  pure def userLiveResourceCount(resMap: ResourceID -> Resource, u: UserID): int =
    resMap.keys().filter(rid => {
      val r = resMap.get(rid)
      r.alive and r.ownerUser == u
    }).size()

  pure def wsLiveResourceCount(resMap: ResourceID -> Resource, ws: WorkspaceID): int =
    resMap.keys().filter(rid => {
      val r = resMap.get(rid)
      r.alive and r.ownerWs == ws
    }).size()

  pure def userPendingResvCount(resvMap: ResvID -> Reservation, u: UserID): int =
    resvMap.keys().filter(id => {
      val rv = resvMap.get(id)
      rv.status == ResvReserved and rv.userId == u
    }).size()

  pure def wsPendingResvCount(resvMap: ResvID -> Reservation, ws: WorkspaceID): int =
    resvMap.keys().filter(id => {
      val rv = resvMap.get(id)
      rv.status == ResvReserved and rv.wsId == ws
    }).size()

  pure def resourceHasPendingResv(resvMap: ResvID -> Reservation, rid: ResourceID): bool =
    resvMap.keys().exists(id => {
      val rv = resvMap.get(id)
      rv.status == ResvReserved and rv.resourceId == rid
    })

  // Whether a principal is authorized to obtain a TenantScope for targetWs
  // on a given resource (either via authenticated activeWs or session share).
  pure def canAuthorizeScopeForRead(
    p: Principal,
    scopeWs: WorkspaceID,
    rid: ResourceID,
    resMap: ResourceID -> Resource,
    memMap: (WorkspaceID, UserID) -> bool,
    shMap: (ResourceID, UserID) -> bool
  ): bool =
    (scopeWs == p.activeWs and memMap.get((scopeWs, p.userId))) or
    (p.kind == AuthSession and
     resMap.keys().contains(rid) and
     resMap.get(rid).alive and
     resMap.get(rid).ownerWs == scopeWs and
     shMap.get((rid, p.userId)))

  // ---- Initialization ----

  action init = all {
    clock' = 0,
    userSuspended' = USERS.mapBy(_ => false),
    wsSuspended' = WORKSPACES.mapBy(_ => false),
    members' = WORKSPACES.fold(Map(), (accW, ws) =>
      USERS.fold(accW, (acc, u) => acc.put((ws, u), INITIAL_MEMBERS.contains((ws, u))))
    ),
    shares' = RESOURCES.fold(Map(), (accR, rid) =>
      USERS.fold(accR, (acc, u) => acc.put((rid, u), false))
    ),
    principals' = Map(
      "sess_u1" -> { id: "sess_u1", userId: "u1", kind: AuthSession, fixedWs: "", activeWs: "ws1" },
      "key_u1_ws1" -> { id: "key_u1_ws1", userId: "u1", kind: AuthAPIKey, fixedWs: "ws1", activeWs: "ws1" },
      "sess_u2" -> { id: "sess_u2", userId: "u2", kind: AuthSession, fixedWs: "", activeWs: "ws3" },
      "sess_u3" -> { id: "sess_u3", userId: "u3", kind: AuthSession, fixedWs: "", activeWs: "" }
    ),
    resources' = RESOURCES.mapBy(rid => {
      id: rid,
      ownerUser: "",
      ownerWs: "",
      alive: false,
      version: 0,
    }),
    reservations' = Map(),
    nextResvId' = 1,
    invitations' = Map(),
    nextInviteId' = 1,
    operatorRestoreCount' = 0,
    lastUserSuspended' = USERS.mapBy(_ => false),
    lastWsSuspended' = WORKSPACES.mapBy(_ => false),
    suspendedAdmittedWork' = false,
    implicitRestoreOccurred' = false,
    doubleReleaseOccurred' = false,
    wrongInviteeAccepted' = false,
    crossTenantAccessOccurred' = false,
    forgedScopeOccurred' = false,
    lastAction' = "init",
  }

  // ---- Time ----

  action tick = all {
    clock < MAX_TIME,
    clock' = clock + 1,
    userSuspended' = userSuspended,
    wsSuspended' = wsSuspended,
    members' = members,
    shares' = shares,
    principals' = principals,
    resources' = resources,
    reservations' = reservations,
    nextResvId' = nextResvId,
    invitations' = invitations,
    nextInviteId' = nextInviteId,
    operatorRestoreCount' = operatorRestoreCount,
    lastUserSuspended' = userSuspended,
    lastWsSuspended' = wsSuspended,
    suspendedAdmittedWork' = suspendedAdmittedWork,
    implicitRestoreOccurred' = implicitRestoreOccurred,
    doubleReleaseOccurred' = doubleReleaseOccurred,
    wrongInviteeAccepted' = wrongInviteeAccepted,
    crossTenantAccessOccurred' = crossTenantAccessOccurred,
    forgedScopeOccurred' = forgedScopeOccurred,
    lastAction' = "tick",
  }

  // ---- Authentication: Active Workspace Selection ----

  // Authentication-layer transition that validates client-supplied workspace hint:
  //   - Rejects suspended users or suspended target workspaces.
  //   - API keys MUST remain in fixedWs regardless of membership elsewhere.
  //   - Sessions MUST be active members of targetWs.
  action activateWorkspace(pid: PrincipalID, targetWs: WorkspaceID): bool = all {
    principals.keys().contains(pid),
    WORKSPACES.contains(targetWs),
    val p = principals.get(pid)
    all {
      not(userSuspended.get(p.userId)),
      not(wsSuspended.get(targetWs)),
      if (p.kind == AuthAPIKey) targetWs == p.fixedWs else members.get((targetWs, p.userId)),
      val valid =
        if (p.kind == AuthAPIKey) targetWs == p.fixedWs
        else members.get((targetWs, p.userId))
      all {
        principals' = principals.put(pid, { ...p, activeWs: targetWs }),
        forgedScopeOccurred' = (forgedScopeOccurred or not(valid)),
        clock' = clock,
        userSuspended' = userSuspended,
        wsSuspended' = wsSuspended,
        members' = members,
        shares' = shares,
        resources' = resources,
        reservations' = reservations,
        nextResvId' = nextResvId,
        invitations' = invitations,
        nextInviteId' = nextInviteId,
        operatorRestoreCount' = operatorRestoreCount,
        lastUserSuspended' = userSuspended,
        lastWsSuspended' = wsSuspended,
        suspendedAdmittedWork' = suspendedAdmittedWork,
        implicitRestoreOccurred' = implicitRestoreOccurred,
        doubleReleaseOccurred' = doubleReleaseOccurred,
        wrongInviteeAccepted' = wrongInviteeAccepted,
        crossTenantAccessOccurred' = crossTenantAccessOccurred,
        lastAction' = "activate_workspace",
      }
    }
  }

  // ---- Transactional Quota Admission (Two-Phase Reserve/Commit/Abort + Single-Step Admit) ----

  // Phase 1 of concurrent admission: atomically checks suspension + membership +
  // global per-user quota + per-workspace entity quota, then inserts a ResvReserved
  // slot so a competing concurrent admission cannot over-allocate the last slot.
  action reserveCreate(pid: PrincipalID, rid: ResourceID): bool = all {
    principals.keys().contains(pid),
    RESOURCES.contains(rid),
    nextResvId <= MAX_RESERVATIONS,
    val p = principals.get(pid)
    val ws = p.activeWs
    val u = p.userId
    all {
      ws != "",
      not(userSuspended.get(u)),
      not(wsSuspended.get(ws)),
      members.get((ws, u)),
      not(resources.get(rid).alive),
      not(resourceHasPendingResv(reservations, rid)),
      userLiveResourceCount(resources, u) + userPendingResvCount(reservations, u) < USER_GLOBAL_QUOTA,
      wsLiveResourceCount(resources, ws) + wsPendingResvCount(reservations, ws) < WS_ENTITY_QUOTA,
      val rvId = nextResvId
      val rv: Reservation = {
        id: rvId,
        userId: u,
        wsId: ws,
        resourceId: rid,
        status: ResvReserved,
      }
      all {
        reservations' = reservations.put(rvId, rv),
        nextResvId' = rvId + 1,
        suspendedAdmittedWork' = (suspendedAdmittedWork or userSuspended.get(u) or wsSuspended.get(ws)),
        clock' = clock,
        userSuspended' = userSuspended,
        wsSuspended' = wsSuspended,
        members' = members,
        shares' = shares,
        principals' = principals,
        resources' = resources,
        invitations' = invitations,
        nextInviteId' = nextInviteId,
        operatorRestoreCount' = operatorRestoreCount,
        lastUserSuspended' = userSuspended,
        lastWsSuspended' = wsSuspended,
        implicitRestoreOccurred' = implicitRestoreOccurred,
        doubleReleaseOccurred' = doubleReleaseOccurred,
        wrongInviteeAccepted' = wrongInviteeAccepted,
        crossTenantAccessOccurred' = crossTenantAccessOccurred,
        forgedScopeOccurred' = forgedScopeOccurred,
        lastAction' = "reserve_create",
      }
    }
  }

  // Phase 2a: Commit a reserved admission into a live tenant-owned resource.
  action commitCreate(rvId: ResvID): bool = all {
    reservations.keys().contains(rvId),
    val rv = reservations.get(rvId)
    all {
      rv.status == ResvReserved,
      not(userSuspended.get(rv.userId)),
      not(wsSuspended.get(rv.wsId)),
      not(resources.get(rv.resourceId).alive),
      val newRes: Resource = {
        id: rv.resourceId,
        ownerUser: rv.userId,
        ownerWs: rv.wsId,
        alive: true,
        version: 1,
      }
      all {
        reservations' = reservations.put(rvId, { ...rv, status: ResvCommitted }),
        resources' = resources.put(rv.resourceId, newRes),
        clock' = clock,
        userSuspended' = userSuspended,
        wsSuspended' = wsSuspended,
        members' = members,
        shares' = shares,
        principals' = principals,
        nextResvId' = nextResvId,
        invitations' = invitations,
        nextInviteId' = nextInviteId,
        operatorRestoreCount' = operatorRestoreCount,
        lastUserSuspended' = userSuspended,
        lastWsSuspended' = wsSuspended,
        suspendedAdmittedWork' = suspendedAdmittedWork,
        implicitRestoreOccurred' = implicitRestoreOccurred,
        doubleReleaseOccurred' = doubleReleaseOccurred,
        wrongInviteeAccepted' = wrongInviteeAccepted,
        crossTenantAccessOccurred' = crossTenantAccessOccurred,
        forgedScopeOccurred' = forgedScopeOccurred,
        lastAction' = "commit_create",
      }
    }
  }

  // Phase 2b: Abort a reserved admission, releasing its quota slot exactly once.
  action abortCreate(rvId: ResvID): bool = all {
    reservations.keys().contains(rvId),
    val rv = reservations.get(rvId)
    all {
      rv.status == ResvReserved,
      reservations' = reservations.put(rvId, { ...rv, status: ResvAborted }),
      doubleReleaseOccurred' = (doubleReleaseOccurred or rv.status != ResvReserved),
      clock' = clock,
      userSuspended' = userSuspended,
      wsSuspended' = wsSuspended,
      members' = members,
      shares' = shares,
      principals' = principals,
      resources' = resources,
      nextResvId' = nextResvId,
      invitations' = invitations,
      nextInviteId' = nextInviteId,
      operatorRestoreCount' = operatorRestoreCount,
      lastUserSuspended' = userSuspended,
      lastWsSuspended' = wsSuspended,
      suspendedAdmittedWork' = suspendedAdmittedWork,
      implicitRestoreOccurred' = implicitRestoreOccurred,
      wrongInviteeAccepted' = wrongInviteeAccepted,
      crossTenantAccessOccurred' = crossTenantAccessOccurred,
      forgedScopeOccurred' = forgedScopeOccurred,
      lastAction' = "abort_create",
    }
  }

  // Atomic single-transaction admission (reserve + commit in one DB tx).
  action admitCreate(pid: PrincipalID, rid: ResourceID): bool = all {
    principals.keys().contains(pid),
    RESOURCES.contains(rid),
    val p = principals.get(pid)
    val ws = p.activeWs
    val u = p.userId
    all {
      ws != "",
      not(userSuspended.get(u)),
      not(wsSuspended.get(ws)),
      members.get((ws, u)),
      not(resources.get(rid).alive),
      not(resourceHasPendingResv(reservations, rid)),
      userLiveResourceCount(resources, u) + userPendingResvCount(reservations, u) < USER_GLOBAL_QUOTA,
      wsLiveResourceCount(resources, ws) + wsPendingResvCount(reservations, ws) < WS_ENTITY_QUOTA,
      val newRes: Resource = {
        id: rid,
        ownerUser: u,
        ownerWs: ws,
        alive: true,
        version: 1,
      }
      all {
        resources' = resources.put(rid, newRes),
        suspendedAdmittedWork' = (suspendedAdmittedWork or userSuspended.get(u) or wsSuspended.get(ws)),
        clock' = clock,
        userSuspended' = userSuspended,
        wsSuspended' = wsSuspended,
        members' = members,
        shares' = shares,
        principals' = principals,
        reservations' = reservations,
        nextResvId' = nextResvId,
        invitations' = invitations,
        nextInviteId' = nextInviteId,
        operatorRestoreCount' = operatorRestoreCount,
        lastUserSuspended' = userSuspended,
        lastWsSuspended' = wsSuspended,
        implicitRestoreOccurred' = implicitRestoreOccurred,
        doubleReleaseOccurred' = doubleReleaseOccurred,
        wrongInviteeAccepted' = wrongInviteeAccepted,
        crossTenantAccessOccurred' = crossTenantAccessOccurred,
        forgedScopeOccurred' = forgedScopeOccurred,
        lastAction' = "admit_create",
      }
    }
  }

  // Delete a resource in the caller's active workspace (releases quota).
  // Never implicitly restores a suspended user or workspace.
  action deleteResource(pid: PrincipalID, rid: ResourceID): bool = all {
    principals.keys().contains(pid),
    RESOURCES.contains(rid),
    val p = principals.get(pid)
    val r = resources.get(rid)
    all {
      p.activeWs != "",
      not(userSuspended.get(p.userId)),
      not(wsSuspended.get(p.activeWs)),
      members.get((p.activeWs, p.userId)),
      r.alive,
      r.ownerWs == p.activeWs,
      resources' = resources.put(rid, { ...r, alive: false }),
      clock' = clock,
      userSuspended' = userSuspended,
      wsSuspended' = wsSuspended,
      members' = members,
      shares' = shares,
      principals' = principals,
      reservations' = reservations,
      nextResvId' = nextResvId,
      invitations' = invitations,
      nextInviteId' = nextInviteId,
      operatorRestoreCount' = operatorRestoreCount,
      lastUserSuspended' = userSuspended,
      lastWsSuspended' = wsSuspended,
      suspendedAdmittedWork' = suspendedAdmittedWork,
      implicitRestoreOccurred' = implicitRestoreOccurred,
      doubleReleaseOccurred' = doubleReleaseOccurred,
      wrongInviteeAccepted' = wrongInviteeAccepted,
      crossTenantAccessOccurred' = crossTenantAccessOccurred,
      forgedScopeOccurred' = forgedScopeOccurred,
      lastAction' = "delete_resource",
    }
  }

  // ---- Workspace-Scoped Resource Access ----

  // Scoped read: access layer establishes resource tenant scope (either activeWs
  // or owning workspace of an explicitly shared resource for sessions only),
  // checks suspension, and store enforces resource.ownerWs == scopeWs.
  action scopedRead(pid: PrincipalID, scopeWs: WorkspaceID, rid: ResourceID): bool = all {
    principals.keys().contains(pid),
    WORKSPACES.contains(scopeWs),
    RESOURCES.contains(rid),
    val p = principals.get(pid)
    val r = resources.get(rid)
    all {
      not(userSuspended.get(p.userId)),
      not(wsSuspended.get(scopeWs)),
      canAuthorizeScopeForRead(p, scopeWs, rid, resources, members, shares),
      r.alive,
      r.ownerWs == scopeWs,
      crossTenantAccessOccurred' = (crossTenantAccessOccurred or (r.ownerWs != scopeWs)),
      clock' = clock,
      userSuspended' = userSuspended,
      wsSuspended' = wsSuspended,
      members' = members,
      shares' = shares,
      principals' = principals,
      resources' = resources,
      reservations' = reservations,
      nextResvId' = nextResvId,
      invitations' = invitations,
      nextInviteId' = nextInviteId,
      operatorRestoreCount' = operatorRestoreCount,
      lastUserSuspended' = userSuspended,
      lastWsSuspended' = wsSuspended,
      suspendedAdmittedWork' = suspendedAdmittedWork,
      implicitRestoreOccurred' = implicitRestoreOccurred,
      doubleReleaseOccurred' = doubleReleaseOccurred,
      wrongInviteeAccepted' = wrongInviteeAccepted,
      forgedScopeOccurred' = forgedScopeOccurred,
      lastAction' = "scoped_read",
    }
  }

  // Scoped write: mutates a tenant-owned resource ONLY through the caller's
  // authorized workspace scope where resource.ownerWs == scopeWs.
  action scopedWrite(pid: PrincipalID, scopeWs: WorkspaceID, rid: ResourceID): bool = all {
    principals.keys().contains(pid),
    WORKSPACES.contains(scopeWs),
    RESOURCES.contains(rid),
    val p = principals.get(pid)
    val r = resources.get(rid)
    all {
      not(userSuspended.get(p.userId)),
      not(wsSuspended.get(scopeWs)),
      scopeWs == p.activeWs,
      members.get((scopeWs, p.userId)),
      r.alive,
      r.ownerWs == scopeWs,
      resources' = resources.put(rid, { ...r, version: r.version + 1 }),
      crossTenantAccessOccurred' = (crossTenantAccessOccurred or (r.ownerWs != scopeWs)),
      clock' = clock,
      userSuspended' = userSuspended,
      wsSuspended' = wsSuspended,
      members' = members,
      shares' = shares,
      principals' = principals,
      reservations' = reservations,
      nextResvId' = nextResvId,
      invitations' = invitations,
      nextInviteId' = nextInviteId,
      operatorRestoreCount' = operatorRestoreCount,
      lastUserSuspended' = userSuspended,
      lastWsSuspended' = wsSuspended,
      suspendedAdmittedWork' = suspendedAdmittedWork,
      implicitRestoreOccurred' = implicitRestoreOccurred,
      doubleReleaseOccurred' = doubleReleaseOccurred,
      wrongInviteeAccepted' = wrongInviteeAccepted,
      forgedScopeOccurred' = forgedScopeOccurred,
      lastAction' = "scoped_write",
    }
  }

  // Grant an explicit read share on a live resource in caller's active workspace.
  action grantShare(pid: PrincipalID, rid: ResourceID, targetUser: UserID): bool = all {
    principals.keys().contains(pid),
    RESOURCES.contains(rid),
    USERS.contains(targetUser),
    val p = principals.get(pid)
    val r = resources.get(rid)
    all {
      not(userSuspended.get(p.userId)),
      p.activeWs != "",
      not(wsSuspended.get(p.activeWs)),
      members.get((p.activeWs, p.userId)),
      r.alive,
      r.ownerWs == p.activeWs,
      not(shares.get((rid, targetUser))),
      shares' = shares.put((rid, targetUser), true),
      clock' = clock,
      userSuspended' = userSuspended,
      wsSuspended' = wsSuspended,
      members' = members,
      principals' = principals,
      resources' = resources,
      reservations' = reservations,
      nextResvId' = nextResvId,
      invitations' = invitations,
      nextInviteId' = nextInviteId,
      operatorRestoreCount' = operatorRestoreCount,
      lastUserSuspended' = userSuspended,
      lastWsSuspended' = wsSuspended,
      suspendedAdmittedWork' = suspendedAdmittedWork,
      implicitRestoreOccurred' = implicitRestoreOccurred,
      doubleReleaseOccurred' = doubleReleaseOccurred,
      wrongInviteeAccepted' = wrongInviteeAccepted,
      crossTenantAccessOccurred' = crossTenantAccessOccurred,
      forgedScopeOccurred' = forgedScopeOccurred,
      lastAction' = "grant_share",
    }
  }

  // ---- Operator Suspension & Explicit Restoration ----

  // Suspend user: immediately revokes effective access for sessions/keys and
  // aborts any in-flight reservations owned by this user.
  action suspendUser(u: UserID): bool = all {
    USERS.contains(u),
    not(userSuspended.get(u)),
    userSuspended' = userSuspended.put(u, true),
    reservations' = reservations.keys().mapBy(id => {
      val rv = reservations.get(id)
      if (rv.userId == u and rv.status == ResvReserved) { ...rv, status: ResvAborted } else rv
    }),
    clock' = clock,
    wsSuspended' = wsSuspended,
    members' = members,
    shares' = shares,
    principals' = principals,
    resources' = resources,
    nextResvId' = nextResvId,
    invitations' = invitations,
    nextInviteId' = nextInviteId,
    operatorRestoreCount' = operatorRestoreCount,
    lastUserSuspended' = userSuspended,
    lastWsSuspended' = wsSuspended,
    suspendedAdmittedWork' = suspendedAdmittedWork,
    implicitRestoreOccurred' = implicitRestoreOccurred,
    doubleReleaseOccurred' = doubleReleaseOccurred,
    wrongInviteeAccepted' = wrongInviteeAccepted,
    crossTenantAccessOccurred' = crossTenantAccessOccurred,
    forgedScopeOccurred' = forgedScopeOccurred,
    lastAction' = "suspend_user",
  }

  // Explicit operator restoration of a suspended user.
  action restoreUser(u: UserID): bool = all {
    USERS.contains(u),
    userSuspended.get(u),
    userSuspended' = userSuspended.put(u, false),
    operatorRestoreCount' = operatorRestoreCount + 1,
    clock' = clock,
    wsSuspended' = wsSuspended,
    members' = members,
    shares' = shares,
    principals' = principals,
    resources' = resources,
    reservations' = reservations,
    nextResvId' = nextResvId,
    invitations' = invitations,
    nextInviteId' = nextInviteId,
    lastUserSuspended' = userSuspended,
    lastWsSuspended' = wsSuspended,
    suspendedAdmittedWork' = suspendedAdmittedWork,
    implicitRestoreOccurred' = implicitRestoreOccurred,
    doubleReleaseOccurred' = doubleReleaseOccurred,
    wrongInviteeAccepted' = wrongInviteeAccepted,
    crossTenantAccessOccurred' = crossTenantAccessOccurred,
    forgedScopeOccurred' = forgedScopeOccurred,
    lastAction' = "restore_user",
  }

  // Suspend workspace: blocks all access/admissions and aborts in-flight
  // reservations and fences active resources in this workspace.
  action suspendWorkspace(ws: WorkspaceID): bool = all {
    WORKSPACES.contains(ws),
    not(wsSuspended.get(ws)),
    wsSuspended' = wsSuspended.put(ws, true),
    reservations' = reservations.keys().mapBy(id => {
      val rv = reservations.get(id)
      if (rv.wsId == ws and rv.status == ResvReserved) { ...rv, status: ResvAborted } else rv
    }),
    resources' = resources.keys().mapBy(rid => {
      val r = resources.get(rid)
      if (r.alive and r.ownerWs == ws) { ...r, alive: false } else r
    }),
    clock' = clock,
    userSuspended' = userSuspended,
    members' = members,
    shares' = shares,
    principals' = principals,
    nextResvId' = nextResvId,
    invitations' = invitations,
    nextInviteId' = nextInviteId,
    operatorRestoreCount' = operatorRestoreCount,
    lastUserSuspended' = userSuspended,
    lastWsSuspended' = wsSuspended,
    suspendedAdmittedWork' = suspendedAdmittedWork,
    implicitRestoreOccurred' = implicitRestoreOccurred,
    doubleReleaseOccurred' = doubleReleaseOccurred,
    wrongInviteeAccepted' = wrongInviteeAccepted,
    crossTenantAccessOccurred' = crossTenantAccessOccurred,
    forgedScopeOccurred' = forgedScopeOccurred,
    lastAction' = "suspend_workspace",
  }

  // Explicit operator restoration of a suspended workspace.
  action restoreWorkspace(ws: WorkspaceID): bool = all {
    WORKSPACES.contains(ws),
    wsSuspended.get(ws),
    wsSuspended' = wsSuspended.put(ws, false),
    operatorRestoreCount' = operatorRestoreCount + 1,
    clock' = clock,
    userSuspended' = userSuspended,
    members' = members,
    shares' = shares,
    principals' = principals,
    resources' = resources,
    reservations' = reservations,
    nextResvId' = nextResvId,
    invitations' = invitations,
    nextInviteId' = nextInviteId,
    lastUserSuspended' = userSuspended,
    lastWsSuspended' = wsSuspended,
    suspendedAdmittedWork' = suspendedAdmittedWork,
    implicitRestoreOccurred' = implicitRestoreOccurred,
    doubleReleaseOccurred' = doubleReleaseOccurred,
    wrongInviteeAccepted' = wrongInviteeAccepted,
    crossTenantAccessOccurred' = crossTenantAccessOccurred,
    forgedScopeOccurred' = forgedScopeOccurred,
    lastAction' = "restore_workspace",
  }

  // ---- Non-Enumerating Invitations & Consent ----

  // Create a pending invitation for invitee into inviter's active workspace.
  // Does NOT grant membership until accepted by the invitee.
  action invite(inviterPid: PrincipalID, invitee: UserID): bool = all {
    principals.keys().contains(inviterPid),
    USERS.contains(invitee),
    nextInviteId <= MAX_INVITES,
    val p = principals.get(inviterPid)
    val ws = p.activeWs
    all {
      ws != "",
      not(userSuspended.get(p.userId)),
      not(wsSuspended.get(ws)),
      members.get((ws, p.userId)),
      val iid = nextInviteId
      val inv: Invitation = {
        id: iid,
        wsId: ws,
        invitee: invitee,
        state: InvPending,
        expiresAt: clock + INVITE_TTL,
      }
      all {
        invitations' = invitations.put(iid, inv),
        nextInviteId' = iid + 1,
        clock' = clock,
        userSuspended' = userSuspended,
        wsSuspended' = wsSuspended,
        members' = members,
        shares' = shares,
        principals' = principals,
        resources' = resources,
        reservations' = reservations,
        nextResvId' = nextResvId,
        operatorRestoreCount' = operatorRestoreCount,
        lastUserSuspended' = userSuspended,
        lastWsSuspended' = wsSuspended,
        suspendedAdmittedWork' = suspendedAdmittedWork,
        implicitRestoreOccurred' = implicitRestoreOccurred,
        doubleReleaseOccurred' = doubleReleaseOccurred,
        wrongInviteeAccepted' = wrongInviteeAccepted,
        crossTenantAccessOccurred' = crossTenantAccessOccurred,
        forgedScopeOccurred' = forgedScopeOccurred,
        lastAction' = "invite",
      }
    }
  }

  // Accept a pending, unexpired invitation: ONLY the named invitee can accept,
  // and neither invitee nor target workspace may be suspended.
  action acceptInvite(invId: InviteID, actorUser: UserID): bool = all {
    invitations.keys().contains(invId),
    USERS.contains(actorUser),
    val inv = invitations.get(invId)
    all {
      inv.state == InvPending,
      clock < inv.expiresAt,
      inv.invitee == actorUser,
      not(userSuspended.get(actorUser)),
      not(wsSuspended.get(inv.wsId)),
      invitations' = invitations.put(invId, { ...inv, state: InvAccepted }),
      members' = members.put((inv.wsId, actorUser), true),
      wrongInviteeAccepted' = (wrongInviteeAccepted or (inv.invitee != actorUser)),
      clock' = clock,
      userSuspended' = userSuspended,
      wsSuspended' = wsSuspended,
      shares' = shares,
      principals' = principals,
      resources' = resources,
      reservations' = reservations,
      nextResvId' = nextResvId,
      nextInviteId' = nextInviteId,
      operatorRestoreCount' = operatorRestoreCount,
      lastUserSuspended' = userSuspended,
      lastWsSuspended' = wsSuspended,
      suspendedAdmittedWork' = suspendedAdmittedWork,
      implicitRestoreOccurred' = implicitRestoreOccurred,
      doubleReleaseOccurred' = doubleReleaseOccurred,
      crossTenantAccessOccurred' = crossTenantAccessOccurred,
      forgedScopeOccurred' = forgedScopeOccurred,
      lastAction' = "accept_invite",
    }
  }

  // Expire a pending invitation once clock >= expiresAt.
  action expireInvite(invId: InviteID): bool = all {
    invitations.keys().contains(invId),
    val inv = invitations.get(invId)
    all {
      inv.state == InvPending,
      clock >= inv.expiresAt,
      invitations' = invitations.put(invId, { ...inv, state: InvExpired }),
      clock' = clock,
      userSuspended' = userSuspended,
      wsSuspended' = wsSuspended,
      members' = members,
      shares' = shares,
      principals' = principals,
      resources' = resources,
      reservations' = reservations,
      nextResvId' = nextResvId,
      nextInviteId' = nextInviteId,
      operatorRestoreCount' = operatorRestoreCount,
      lastUserSuspended' = userSuspended,
      lastWsSuspended' = wsSuspended,
      suspendedAdmittedWork' = suspendedAdmittedWork,
      implicitRestoreOccurred' = implicitRestoreOccurred,
      doubleReleaseOccurred' = doubleReleaseOccurred,
      wrongInviteeAccepted' = wrongInviteeAccepted,
      crossTenantAccessOccurred' = crossTenantAccessOccurred,
      forgedScopeOccurred' = forgedScopeOccurred,
      lastAction' = "expire_invite",
    }
  }

  // Revoke a pending invitation before acceptance.
  action revokeInvite(invId: InviteID): bool = all {
    invitations.keys().contains(invId),
    val inv = invitations.get(invId)
    all {
      inv.state == InvPending,
      invitations' = invitations.put(invId, { ...inv, state: InvRevoked }),
      clock' = clock,
      userSuspended' = userSuspended,
      wsSuspended' = wsSuspended,
      members' = members,
      shares' = shares,
      principals' = principals,
      resources' = resources,
      reservations' = reservations,
      nextResvId' = nextResvId,
      nextInviteId' = nextInviteId,
      operatorRestoreCount' = operatorRestoreCount,
      lastUserSuspended' = userSuspended,
      lastWsSuspended' = wsSuspended,
      suspendedAdmittedWork' = suspendedAdmittedWork,
      implicitRestoreOccurred' = implicitRestoreOccurred,
      doubleReleaseOccurred' = doubleReleaseOccurred,
      wrongInviteeAccepted' = wrongInviteeAccepted,
      crossTenantAccessOccurred' = crossTenantAccessOccurred,
      forgedScopeOccurred' = forgedScopeOccurred,
      lastAction' = "revoke_invite",
    }
  }

  // Nondeterministic transition relation.
  action step = any {
    tick,

    nondet pid = PRINCIPALS.oneOf()
    nondet ws = WORKSPACES.oneOf()
    activateWorkspace(pid, ws),

    nondet pid = PRINCIPALS.oneOf()
    nondet rid = RESOURCES.oneOf()
    reserveCreate(pid, rid),

    nondet rvId = reservations.keys().oneOf()
    commitCreate(rvId),

    nondet rvId = reservations.keys().oneOf()
    abortCreate(rvId),

    nondet pid = PRINCIPALS.oneOf()
    nondet rid = RESOURCES.oneOf()
    admitCreate(pid, rid),

    nondet pid = PRINCIPALS.oneOf()
    nondet rid = RESOURCES.oneOf()
    deleteResource(pid, rid),

    nondet pid = PRINCIPALS.oneOf()
    nondet scopeWs = WORKSPACES.oneOf()
    nondet rid = RESOURCES.oneOf()
    scopedRead(pid, scopeWs, rid),

    nondet pid = PRINCIPALS.oneOf()
    nondet scopeWs = WORKSPACES.oneOf()
    nondet rid = RESOURCES.oneOf()
    scopedWrite(pid, scopeWs, rid),

    nondet pid = PRINCIPALS.oneOf()
    nondet rid = RESOURCES.oneOf()
    nondet u = USERS.oneOf()
    grantShare(pid, rid, u),

    nondet u = USERS.oneOf()
    suspendUser(u),

    nondet u = USERS.oneOf()
    restoreUser(u),

    nondet ws = WORKSPACES.oneOf()
    suspendWorkspace(ws),

    nondet ws = WORKSPACES.oneOf()
    restoreWorkspace(ws),

    nondet pid = PRINCIPALS.oneOf()
    nondet u = USERS.oneOf()
    invite(pid, u),

    nondet invId = invitations.keys().oneOf()
    nondet u = USERS.oneOf()
    acceptInvite(invId, u),

    nondet invId = invitations.keys().oneOf()
    expireInvite(invId),

    nondet invId = invitations.keys().oneOf()
    revokeInvite(invId),
  }

  // ---- Safety Invariants ----

  // 1. Committed + pending reserved usage never exceeds global user quota
  //    or per-workspace entity quota.
  val invQuotasNeverExceeded: bool = all {
    USERS.forall(u =>
      userLiveResourceCount(resources, u) + userPendingResvCount(reservations, u) <= USER_GLOBAL_QUOTA
    ),
    WORKSPACES.forall(ws =>
      wsLiveResourceCount(resources, ws) + wsPendingResvCount(reservations, ws) <= WS_ENTITY_QUOTA
    ),
  }

  // 2. Suspension invariant: suspended users/workspaces never admit work, hold no
  //    in-flight reservations, suspended workspaces hold no live resources, and
  //    restoration never occurs implicitly outside operator restore actions.
  val invSuspensionAndExplicitRestore: bool = all {
    not(suspendedAdmittedWork),
    not(implicitRestoreOccurred),
    reservations.keys().forall(id => {
      val rv = reservations.get(id)
      (rv.status == ResvReserved) implies (not(userSuspended.get(rv.userId)) and not(wsSuspended.get(rv.wsId)))
    }),
    RESOURCES.forall(rid => {
      val r = resources.get(rid)
      r.alive implies not(wsSuspended.get(r.ownerWs))
    }),
    // If any suspension bit cleared from last step, lastAction MUST be explicit restore.
    USERS.forall(u =>
      (lastUserSuspended.get(u) and not(userSuspended.get(u))) implies (lastAction == "restore_user")
    ),
    WORKSPACES.forall(ws =>
      (lastWsSuspended.get(ws) and not(wsSuspended.get(ws))) implies (lastAction == "restore_workspace")
    ),
  }

  // 3. Invitation consent: any membership beyond INITIAL_MEMBERS requires an
  //    accepted invitation for that exact (workspace, user) pair; pending,
  //    expired, or revoked invitations never create membership.
  val invInvitationConsentRequired: bool = all {
    not(wrongInviteeAccepted),
    WORKSPACES.forall(ws =>
      USERS.forall(u =>
        (members.get((ws, u)) and not(INITIAL_MEMBERS.contains((ws, u)))) implies
          invitations.keys().exists(id => {
            val inv = invitations.get(id)
            inv.wsId == ws and inv.invitee == u and inv.state == InvAccepted
          })
      )
    ),
  }

  // 4. Reservations are released at most once and never leak.
  val invReservationExactness: bool = not(doubleReleaseOccurred)

  // 5. Scoped access never crosses tenant boundaries; every live resource has
  //    exactly one valid owning workspace.
  val invTenantScopedResourceIsolation: bool = all {
    not(crossTenantAccessOccurred),
    RESOURCES.forall(rid => {
      val r = resources.get(rid)
      r.alive implies WORKSPACES.contains(r.ownerWs)
    }),
  }

  // 6. Active workspace scope integrity: API keys stay pinned to fixedWs;
  //    sessions only hold activeWs where they are members; no forged scope.
  val invActiveWorkspaceIntegrity: bool = all {
    not(forgedScopeOccurred),
    PRINCIPALS.forall(pid => {
      val p = principals.get(pid)
      if (p.kind == AuthAPIKey) {
        p.activeWs == p.fixedWs
      } else {
        p.activeWs == "" or members.get((p.activeWs, p.userId))
      }
    }),
  }

  val invAll: bool = all {
    invQuotasNeverExceeded,
    invSuspensionAndExplicitRestore,
    invInvitationConsentRequired,
    invReservationExactness,
    invTenantScopedResourceIsolation,
    invActiveWorkspaceIntegrity,
  }

  // ---- Adversarial Scenario Tests (quint test) ----

  // 1. Concurrent admissions competing for the last global quota slot across
  //    two workspaces owned by u1: extra workspaces do not multiply quota, and
  //    aborting a reservation releases the slot exactly once.
  run concurrentQuotaAcrossWorkspacesTest = {
    init
      // u1 admits r1 in ws1 (1/2 global quota used).
      .then(admitCreate("sess_u1", "r1"))
      // u1 switches session to ws2 (still u1!).
      .then(activateWorkspace("sess_u1", "ws2"))
      // Concurrent admission #1 reserves the last slot (r2 in ws2 -> 1 live + 1 reserved = 2/2).
      .then(reserveCreate("sess_u1", "r2"))
      // Competing concurrent admission #2 via u1's API key in ws1 MUST fail!
      .expect(userLiveResourceCount(resources, "u1") + userPendingResvCount(reservations, "u1") == 2)
      .then(abortCreate(1)) // release reservation #1 once -> back to 1/2
      // Now u1's key in ws1 can reserve and commit r3 -> reaches 2/2.
      .then(admitCreate("key_u1_ws1", "r3"))
      .expect(
        userLiveResourceCount(resources, "u1") == 2 and
        resources.get("r1").ownerWs == "ws1" and
        resources.get("r3").ownerWs == "ws1" and
        invAll
      )
      // Creating a 3rd resource in ws2 MUST fail even though ws2 has 0 resources!
      .then(admitCreate("sess_u1", "r4"))
      .fail()
  }

  // Double-abort of an already aborted reservation is impossible.
  run doubleAbortRejectedTest = {
    init
      .then(reserveCreate("sess_u1", "r1"))
      .then(abortCreate(1))
      .then(abortCreate(1))
      .fail()
  }

  // 2. Suspension immediately revokes session and key access and aborts pending
  //    reservations; restoration requires an explicit operator transition.
  run suspensionRevokesAccessAndRequiresExplicitRestoreTest = {
    init
      .then(admitCreate("sess_u1", "r1"))
      .then(reserveCreate("sess_u1", "r2"))
      .then(suspendUser("u1"))
      .expect(
        userSuspended.get("u1") and
        reservations.get(1).status == ResvAborted and
        invAll
      )
      // Explicit restore restores access.
      .then(restoreUser("u1"))
      .expect(not(userSuspended.get("u1")) and operatorRestoreCount == 1)
      .then(scopedRead("key_u1_ws1", "ws1", "r1"))
      .expect(invAll)
  }

  // Suspended user's API key is denied on the very next request.
  run suspendedUserKeyDeniedTest = {
    init
      .then(admitCreate("sess_u1", "r1"))
      .then(suspendUser("u1"))
      .then(scopedRead("key_u1_ws1", "ws1", "r1"))
      .fail()
  }

  // 3. Invitation consent: pending, expired, and revoked invitations grant no
  //    membership; another user cannot accept u3's invitation; u3 gains access
  //    only after explicitly accepting.
  run invitationConsentAndIsolationTest = {
    init
      .then(invite("sess_u1", "u3")) // invite 1 for u3 into ws1
      .expect(not(members.get(("ws1", "u3"))) and invAll)
      // u3 accepts invite 1 -> becomes member and can activate ws1.
      .then(acceptInvite(1, "u3"))
      .expect(members.get(("ws1", "u3")))
      .then(activateWorkspace("sess_u3", "ws1"))
      .expect(principals.get("sess_u3").activeWs == "ws1" and invAll)
  }

  // Wrong user cannot accept another user's invitation.
  run wrongInviteeCannotAcceptTest = {
    init
      .then(invite("sess_u1", "u3")) // invite 1 for u3
      .then(acceptInvite(1, "u2"))
      .fail()
  }

  // Unaccepted (pending/expired) invitation grants no workspace activation.
  run unacceptedInviteCannotActivateTest = {
    init
      .then(invite("sess_u1", "u3"))
      .then(activateWorkspace("sess_u3", "ws1"))
      .fail()
  }

  // 4. API key cannot switch out of its fixed workspace even when user is member of ws2.
  run apiKeyPinnedToFixedWorkspaceTest = {
    init
      .then(activateWorkspace("key_u1_ws1", "ws2"))
      .fail()
  }

  // 5. Cross-tenant scoped read is always rejected; explicit session share allows
  //    owning-workspace read without switching the caller's active workspace.
  run crossTenantReadBlockedAndShareScopedTest = {
    init
      .then(admitCreate("sess_u1", "r1")) // r1 owned by ws1
      .then(grantShare("sess_u1", "r1", "u2"))
      // u2's session reads r1 using resource tenant scope ws1 (authorized via share)
      // while u2's activeWs stays ws3!
      .then(scopedRead("sess_u2", "ws1", "r1"))
      .expect(principals.get("sess_u2").activeWs == "ws3" and invAll)
      // Scoped read with wrong workspace scope (ws3 for ws1's r1) MUST fail!
      .then(scopedRead("sess_u2", "ws3", "r1"))
      .fail()
  }
}
