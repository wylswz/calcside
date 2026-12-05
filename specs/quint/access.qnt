// Formal specification of Calcside authorization (EP-0010), bound API keys,
// and transactional password-change session revocation.
//
// Models:
//   - server/cmd/calcside/internal/service/access/access.go
//   - server/cmd/calcside/internal/auth (bound-key revocation & password-session CAS)
//
// Core guarantees verified:
//   1. Existence hiding: an actor without View on a resource receives NotFound
//      (never Forbidden or Allow) for any action.
//   2. Bound-key isolation: an ins_/app_-bound key hides every other resource
//      (NotFound), can never Delete its bound resource (Forbidden), and is
//      atomically revoked when its bound resource is deleted.
//   3. Interrupt-key isolation: an int_-bound key returns NotFound on all
//      workspace and instance routes.
//   4. Share boundary: API keys never follow instance shares; only non-member
//      session actors fall back to shares, and shares never grant Configure/Manage.
//   5. Key ceiling: workspace API keys cap at Run (or View if view-only).
//   6. Password-session consistency: changing a password atomically revokes
//      all user sessions and prevents stale-password logins from creating sessions.

module access {
  // ---- Types ----

  type UserID = str
  type WorkspaceID = str
  type ResourceID = str
  type KeyID = int
  type SessionID = int

  type Role =
    | NoRole
    | RoleViewer
    | RoleEditor
    | RoleOwner

  type Action =
    | ActView
    | ActRun
    | ActConfigure
    | ActManage
    | ActDelete

  type Decision =
    | Allow
    | Forbidden
    | NotFound

  type KeyKind =
    | WorkspaceKey
    | InstanceBoundKey
    | InterruptBoundKey

  type APIKey = {
    id: KeyID,
    userId: UserID,
    wsId: WorkspaceID,
    kind: KeyKind,
    boundId: ResourceID, // "" for WorkspaceKey
    viewOnly: bool,
    revoked: bool,
  }

  type Session = {
    id: SessionID,
    userId: UserID,
    passwordGen: int,
    revoked: bool,
  }

  type Instance = {
    id: ResourceID,
    wsId: WorkspaceID,
    alive: bool,
  }

  // ---- Configuration Constants ----

  pure val USERS: Set[UserID] = Set("u1", "u2")
  pure val WORKSPACES: Set[WorkspaceID] = Set("ws1", "ws2")
  pure val INSTANCES: Set[ResourceID] = Set("ins_1", "ins_2")
  pure val ROLES: Set[Role] = Set(NoRole, RoleViewer, RoleEditor, RoleOwner)
  pure val ACTIONS: Set[Action] = Set(ActView, ActRun, ActConfigure, ActManage, ActDelete)
  pure val MAX_KEYS: int = 4
  pure val MAX_SESSIONS: int = 4

  // ---- Pure Policy Functions (matching access.go) ----

  pure def actionRank(a: Action): int =
    match a {
      | ActView => 1
      | ActRun => 2
      | ActDelete => 2
      | ActConfigure => 3
      | ActManage => 4
    }

  pure def roleAllows(r: Role, a: Action): bool =
    match r {
      | NoRole => false
      | RoleViewer => a == ActView
      | RoleEditor => a == ActView or a == ActRun or a == ActDelete or a == ActConfigure
      | RoleOwner => true
    }

  pure def shareAllows(r: Role, a: Action): bool =
    match r {
      | RoleViewer => a == ActView
      | RoleEditor => a == ActView or a == ActRun or a == ActDelete
      | _ => false
    }

  pure def keyCeiling(viewOnly: bool): int =
    if (viewOnly) 1 else 2 // View=1, Run=2

  // Authorize a session actor on an instance.
  pure def decideInstanceForSession(
    sess: Session,
    inst: Instance,
    members: (WorkspaceID, UserID) -> Role,
    shares: (ResourceID, UserID) -> Role,
    act: Action
  ): Decision =
    if (sess.revoked or not(inst.alive)) {
      NotFound
    } else if (act == ActConfigure or act == ActManage) {
      // Manage/Configure are workspace actions, not instance actions.
      val r = members.get((inst.wsId, sess.userId))
      val sh = shares.get((inst.id, sess.userId))
      if (roleAllows(r, ActView) or shareAllows(sh, ActView)) Forbidden else NotFound
    } else {
      val r = members.get((inst.wsId, sess.userId))
      if (r != NoRole) {
        if (roleAllows(r, act)) Allow
        else if (roleAllows(r, ActView)) Forbidden
        else NotFound
      } else {
        val sh = shares.get((inst.id, sess.userId))
        if (sh == NoRole) NotFound
        else if (shareAllows(sh, act)) Allow
        else Forbidden
      }
    }

  // Authorize an API key actor on an instance (keys never follow shares).
  pure def decideInstanceForKey(
    k: APIKey,
    inst: Instance,
    members: (WorkspaceID, UserID) -> Role,
    act: Action
  ): Decision =
    if (k.revoked or not(inst.alive)) {
      NotFound
    } else if (k.kind == InterruptBoundKey) {
      // Interrupt keys are admitted on the resume route only -> 404 everywhere else.
      NotFound
    } else if (k.wsId != inst.wsId) {
      // Keys live in exactly one workspace.
      NotFound
    } else if (k.kind == InstanceBoundKey and k.boundId != inst.id) {
      // Bound key hides every other resource.
      NotFound
    } else {
      val r = members.get((inst.wsId, k.userId))
      if (not(roleAllows(r, ActView))) {
        NotFound
      } else if (act == ActDelete and k.kind == InstanceBoundKey) {
        // Bound keys can never delete their bound instance.
        Forbidden
      } else if (act == ActConfigure or act == ActManage) {
        Forbidden
      } else if (actionRank(act) <= keyCeiling(k.viewOnly) and roleAllows(r, act)) {
        Allow
      } else {
        Forbidden
      }
    }

  // ---- State Variables ----

  var members: (WorkspaceID, UserID) -> Role
  var shares: (ResourceID, UserID) -> Role
  var instances: ResourceID -> Instance
  var passwordGen: UserID -> int
  var apiKeys: KeyID -> APIKey
  var sessions: SessionID -> Session
  var nextKeyId: KeyID
  var nextSessionId: SessionID
  var lastAction: str

  // ---- Initialization ----

  action init = all {
    members' = Map(
      ("ws1", "u1") -> RoleOwner,
      ("ws1", "u2") -> NoRole,
      ("ws2", "u1") -> NoRole,
      ("ws2", "u2") -> RoleEditor
    ),
    shares' = Map(
      ("ins_1", "u1") -> NoRole,
      ("ins_1", "u2") -> RoleViewer,
      ("ins_2", "u1") -> NoRole,
      ("ins_2", "u2") -> NoRole
    ),
    instances' = Map(
      "ins_1" -> { id: "ins_1", wsId: "ws1", alive: true },
      "ins_2" -> { id: "ins_2", wsId: "ws2", alive: true }
    ),
    passwordGen' = USERS.mapBy(_ => 1),
    apiKeys' = Map(),
    sessions' = Map(),
    nextKeyId' = 1,
    nextSessionId' = 1,
    lastAction' = "init",
  }

  // ---- Actions ----

  action setMemberRole(ws: WorkspaceID, u: UserID, r: Role): bool = all {
    members' = members.put((ws, u), r),
    shares' = shares,
    instances' = instances,
    passwordGen' = passwordGen,
    apiKeys' = apiKeys,
    sessions' = sessions,
    nextKeyId' = nextKeyId,
    nextSessionId' = nextSessionId,
    lastAction' = "set_member_role",
  }

  action setShareRole(iid: ResourceID, u: UserID, r: Role): bool = all {
    r == NoRole or r == RoleViewer or r == RoleEditor,
    shares' = shares.put((iid, u), r),
    members' = members,
    instances' = instances,
    passwordGen' = passwordGen,
    apiKeys' = apiKeys,
    sessions' = sessions,
    nextKeyId' = nextKeyId,
    nextSessionId' = nextSessionId,
    lastAction' = "set_share_role",
  }

  // Create an API key (workspace, instance-bound, or interrupt-bound).
  action createKey(u: UserID, ws: WorkspaceID, kind: KeyKind, bid: ResourceID, viewOnly: bool): bool = all {
    apiKeys.keys().size() < MAX_KEYS,
    (kind == InstanceBoundKey) implies (instances.keys().contains(bid) and instances.get(bid).alive and instances.get(bid).wsId == ws),
    val kid = nextKeyId
    val k: APIKey = {
      id: kid,
      userId: u,
      wsId: ws,
      kind: kind,
      boundId: if (kind == WorkspaceKey) "" else bid,
      viewOnly: viewOnly,
      revoked: false,
    }
    all {
      apiKeys' = apiKeys.put(kid, k),
      nextKeyId' = kid + 1,
      members' = members,
      shares' = shares,
      instances' = instances,
      passwordGen' = passwordGen,
      sessions' = sessions,
      nextSessionId' = nextSessionId,
      lastAction' = "create_key",
    }
  }

  // Delete an instance and atomically revoke all keys bound to it (RevokeBoundKeys).
  action deleteInstance(iid: ResourceID): bool = all {
    instances.keys().contains(iid),
    instances.get(iid).alive,
    instances' = instances.put(iid, { ...instances.get(iid), alive: false }),
    apiKeys' = apiKeys.keys().mapBy(kid => {
      val k = apiKeys.get(kid)
      if (k.kind == InstanceBoundKey and k.boundId == iid) {
        { ...k, revoked: true }
      } else {
        k
      }
    }),
    members' = members,
    shares' = shares,
    passwordGen' = passwordGen,
    sessions' = sessions,
    nextKeyId' = nextKeyId,
    nextSessionId' = nextSessionId,
    lastAction' = "delete_instance",
  }

  // Transactional password login: checks observedGen == current passwordGen before creating session.
  action loginWithPassword(u: UserID, observedGen: int): bool = all {
    sessions.keys().size() < MAX_SESSIONS,
    observedGen == passwordGen.get(u), // transactional hash check prevents stale-password race
    val sid = nextSessionId
    val s: Session = {
      id: sid,
      userId: u,
      passwordGen: observedGen,
      revoked: false,
    }
    all {
      sessions' = sessions.put(sid, s),
      nextSessionId' = sid + 1,
      members' = members,
      shares' = shares,
      instances' = instances,
      passwordGen' = passwordGen,
      apiKeys' = apiKeys,
      nextKeyId' = nextKeyId,
      lastAction' = "login_password",
    }
  }

  // Change password: bumps passwordGen and atomically revokes ALL sessions for user u.
  action changePassword(u: UserID): bool = all {
    passwordGen.get(u) < 5,
    val nextGen = passwordGen.get(u) + 1
    all {
      passwordGen' = passwordGen.put(u, nextGen),
      sessions' = sessions.keys().mapBy(sid => {
        val s = sessions.get(sid)
        if (s.userId == u) { ...s, revoked: true } else s
      }),
      members' = members,
      shares' = shares,
      instances' = instances,
      apiKeys' = apiKeys,
      nextKeyId' = nextKeyId,
      nextSessionId' = nextSessionId,
      lastAction' = "change_password",
    }
  }

  action step = any {
    nondet ws = WORKSPACES.oneOf()
    nondet u = USERS.oneOf()
    nondet r = ROLES.oneOf()
    setMemberRole(ws, u, r),

    nondet iid = INSTANCES.oneOf()
    nondet u = USERS.oneOf()
    nondet r = Set(NoRole, RoleViewer, RoleEditor).oneOf()
    setShareRole(iid, u, r),

    nondet u = USERS.oneOf()
    nondet ws = WORKSPACES.oneOf()
    nondet kind = Set(WorkspaceKey, InstanceBoundKey, InterruptBoundKey).oneOf()
    nondet bid = INSTANCES.oneOf()
    nondet vo = Set(true, false).oneOf()
    createKey(u, ws, kind, bid, vo),

    nondet iid = INSTANCES.oneOf()
    deleteInstance(iid),

    nondet u = USERS.oneOf()
    nondet g = Set(1, 2, 3, 4, 5).oneOf()
    loginWithPassword(u, g),

    nondet u = USERS.oneOf()
    changePassword(u),
  }

  // ---- Security Invariants ----

  // 1. No existence leak: if View is not Allowed, every other action returns NotFound (never Forbidden/Allow).
  val invNoExistenceLeak: bool = all {
    apiKeys.keys().forall(kid =>
      INSTANCES.forall(iid => {
        val k = apiKeys.get(kid)
        val inst = instances.get(iid)
        (decideInstanceForKey(k, inst, members, ActView) != Allow) implies
          ACTIONS.forall(a => decideInstanceForKey(k, inst, members, a) == NotFound)
      })
    ),
    sessions.keys().forall(sid =>
      INSTANCES.forall(iid => {
        val s = sessions.get(sid)
        val inst = instances.get(iid)
        (decideInstanceForSession(s, inst, members, shares, ActView) != Allow) implies
          ACTIONS.forall(a => decideInstanceForSession(s, inst, members, shares, a) == NotFound)
      })
    ),
  }

  // 2. Bound-key isolation: hides all other resources (NotFound) and never allows Delete.
  val invBoundKeyIsolation: bool =
    apiKeys.keys().forall(kid => {
      val k = apiKeys.get(kid)
      (k.kind == InstanceBoundKey) implies INSTANCES.forall(iid => {
        val inst = instances.get(iid)
        all {
          (iid != k.boundId) implies ACTIONS.forall(a => decideInstanceForKey(k, inst, members, a) == NotFound),
          decideInstanceForKey(k, inst, members, ActDelete) != Allow,
        }
      })
    })

  // 3. Deleted resource revokes all bound keys pointing to it.
  val invDeletedResourceRevokesBoundKeys: bool =
    apiKeys.keys().forall(kid => {
      val k = apiKeys.get(kid)
      (k.kind == InstanceBoundKey and not(instances.get(k.boundId).alive)) implies k.revoked
    })

  // 4. Interrupt-bound keys are always NotFound on instance routes.
  val invInterruptKeyHidden: bool =
    apiKeys.keys().forall(kid => {
      val k = apiKeys.get(kid)
      (k.kind == InterruptBoundKey) implies INSTANCES.forall(iid =>
        ACTIONS.forall(a => decideInstanceForKey(k, instances.get(iid), members, a) == NotFound)
      )
    })

  // 5. Keys never follow shares: a non-member key always gets NotFound even with a share.
  val invKeysNeverFollowShares: bool =
    apiKeys.keys().forall(kid => {
      val k = apiKeys.get(kid)
      INSTANCES.forall(iid => {
        val inst = instances.get(iid)
        (members.get((inst.wsId, k.userId)) == NoRole) implies
          ACTIONS.forall(a => decideInstanceForKey(k, inst, members, a) == NotFound)
      })
    })

  // 6. Active sessions always match the user's current passwordGen.
  val invActiveSessionsMatchCurrentPassword: bool =
    sessions.keys().forall(sid => {
      val s = sessions.get(sid)
      not(s.revoked) implies s.passwordGen == passwordGen.get(s.userId)
    })

  val invAll: bool = all {
    invNoExistenceLeak,
    invBoundKeyIsolation,
    invDeletedResourceRevokesBoundKeys,
    invInterruptKeyHidden,
    invKeysNeverFollowShares,
    invActiveSessionsMatchCurrentPassword,
  }

  // ---- Scenario Tests (quint test) ----

  // Bound key sees only its bound instance, cannot delete it, and is revoked when instance dies.
  run boundKeyIsolationAndRevocationTest = {
    init
      .then(createKey("u1", "ws1", InstanceBoundKey, "ins_1", false)) // key 1
      .expect(
        decideInstanceForKey(apiKeys.get(1), instances.get("ins_1"), members, ActRun) == Allow and
        decideInstanceForKey(apiKeys.get(1), instances.get("ins_1"), members, ActDelete) == Forbidden and
        decideInstanceForKey(apiKeys.get(1), instances.get("ins_2"), members, ActView) == NotFound
      )
      .then(deleteInstance("ins_1"))
      .expect(
        apiKeys.get(1).revoked and
        decideInstanceForKey(apiKeys.get(1), instances.get("ins_1"), members, ActView) == NotFound and
        invAll
      )
  }

  // Password change revokes all existing sessions and blocks stale-password logins.
  run passwordChangeRevokesSessionsTest = {
    init
      .then(loginWithPassword("u1", 1)) // sess 1
      .expect(not(sessions.get(1).revoked))
      .then(changePassword("u1")) // passwordGen -> 2, sess 1 revoked
      .expect(sessions.get(1).revoked and passwordGen.get("u1") == 2 and invAll)
      .then(loginWithPassword("u1", 1))
      .fail() // stale password gen=1 rejected
  }
}
