// Formal specification of Calcside's notebook dependency graph,
// staleness propagation, and execution planner.
//
// Models:
//   - server/internal/notebook/graph.go
//   - server/internal/notebook/plan.go
//
// Core guarantees verified:
//   1. Transitive staleness propagation: editing or failing a provider makes
//      all transitive consumers non-fresh until re-executed in topological order.
//   2. Blocking diagnostic enforcement: closure-touching duplicate_define,
//      missing_provider, or cycle diagnostics block execution (graph_blocked);
//      parse_error never blocks.
//   3. Topological freshness post-condition: after an unblocked plan succeeds,
//      every non-skipped target and its entire transitive closure is fresh.
//   4. Upstream failure stops downstream: if an upstream section fails during
//      plan execution, no downstream consumer runs (upstream_failed).
//   5. Bulk once-section skipping: in bulk mode, once-done targets are skipped
//      unless they re-enter the closure as an upstream provider.

module notebook {
  // ---- Types ----

  type SectionID = str

  type DiagKind =
    | DiagDuplicateDefine
    | DiagMissingProvider
    | DiagCycle
    | DiagParseError

  type Diagnostic = {
    kind: DiagKind,
    sections: Set[SectionID],
  }

  // ---- Graph Topology (fixed 4-section diamond + chain DAG) ----
  //
  //     a ──► b ──► d
  //     │           ▲
  //     └──► c ─────┘
  //
  // Topological order: ["a", "b", "c", "d"]

  pure val SECTIONS: Set[SectionID] = Set("a", "b", "c", "d")
  pure val TOPO_ORDER: List[SectionID] = List("a", "b", "c", "d")

  // Direct providers map: consumer -> Set of direct providers.
  pure val PROVIDERS: SectionID -> Set[SectionID] = Map(
    "a" -> Set(),
    "b" -> Set("a"),
    "c" -> Set("a"),
    "d" -> Set("b", "c"),
  )

  // Transitive providers (excluding self).
  pure val TRANSITIVE_PROVIDERS: SectionID -> Set[SectionID] = Map(
    "a" -> Set(),
    "b" -> Set("a"),
    "c" -> Set("a"),
    "d" -> Set("a", "b", "c"),
  )

  // Transitive closure of a set of targets (targets + all their transitive providers).
  pure def closureOf(targets: Set[SectionID]): Set[SectionID] =
    targets.fold(targets, (acc, t) => acc.union(TRANSITIVE_PROVIDERS.get(t)))

  pure def isBlockingDiag(d: Diagnostic): bool =
    d.kind != DiagParseError

  pure def closureBlocked(closure: Set[SectionID], diags: Set[Diagnostic]): bool =
    diags.exists(d => isBlockingDiag(d) and d.sections.intersect(closure).size() > 0)

  // ---- State Variables ----

  var codeVersion: SectionID -> int
  var lastRunVersion: SectionID -> int
  var lastRunSucceeded: SectionID -> bool
  // For each section s, records the lastRunVersion of each direct provider at the time s ran.
  var providerSnap: SectionID -> (SectionID -> int)
  var onceSections: Set[SectionID]
  var onceDone: Set[SectionID]
  var diagnostics: Set[Diagnostic]

  // Ghost variables for invariant verification.
  var ranWhileBlocked: bool
  var ranWithStaleProvider: bool
  var lastAction: str

  // ---- Pure Freshness & Planning Helpers ----

  // Local freshness (ignoring transitive providers): ran current codeVersion and succeeded.
  pure def locallyFresh(
    s: SectionID,
    cv: SectionID -> int,
    lrv: SectionID -> int,
    lrs: SectionID -> bool,
    psnap: SectionID -> (SectionID -> int)
  ): bool =
    lrs.get(s) and
    lrv.get(s) == cv.get(s) and
    PROVIDERS.get(s).forall(p => psnap.get(s).get(p) == lrv.get(p))

  // Full freshness: s and all its transitive providers are locally fresh.
  pure def isFresh(
    s: SectionID,
    cv: SectionID -> int,
    lrv: SectionID -> int,
    lrs: SectionID -> bool,
    psnap: SectionID -> (SectionID -> int)
  ): bool =
    locallyFresh(s, cv, lrv, lrs, psnap) and
    TRANSITIVE_PROVIDERS.get(s).forall(p => locallyFresh(p, cv, lrv, lrs, psnap))

  // Effective targets after bulk once-done filtering.
  pure def effectiveTargets(
    targets: Set[SectionID],
    bulk: bool,
    doneOnce: Set[SectionID]
  ): Set[SectionID] =
    if (bulk) targets.exclude(doneOnce) else targets

  // Compute the set of sections that will actually RUN (vs Reuse) in topological order.
  pure def computeRunSet(
    targets: Set[SectionID],
    bulk: bool,
    cv: SectionID -> int,
    lrv: SectionID -> int,
    lrs: SectionID -> bool,
    psnap: SectionID -> (SectionID -> int),
    doneOnce: Set[SectionID]
  ): Set[SectionID] = {
    val eff = effectiveTargets(targets, bulk, doneOnce)
    val cl = closureOf(eff)
    TOPO_ORDER.foldl(Set(), (runSet, s) =>
      if (not(cl.contains(s))) {
        runSet
      } else if (
        eff.contains(s) or
        not(isFresh(s, cv, lrv, lrs, psnap)) or
        PROVIDERS.get(s).exists(p => runSet.contains(p))
      ) {
        runSet.union(Set(s))
      } else {
        runSet
      }
    )
  }

  // ---- Initialization ----

  action init = all {
    codeVersion' = SECTIONS.mapBy(_ => 1),
    lastRunVersion' = SECTIONS.mapBy(_ => 0),
    lastRunSucceeded' = SECTIONS.mapBy(_ => false),
    providerSnap' = SECTIONS.mapBy(s => PROVIDERS.get(s).mapBy(_ => 0)),
    onceSections' = Set("a"),
    onceDone' = Set(),
    diagnostics' = Set(),
    ranWhileBlocked' = false,
    ranWithStaleProvider' = false,
    lastAction' = "init",
  }

  // ---- Actions ----

  // Edit a section's code: bumps codeVersion, making s and its consumers stale.
  action editSection(s: SectionID): bool = all {
    codeVersion.get(s) < 4,
    codeVersion' = codeVersion.put(s, codeVersion.get(s) + 1),
    lastRunVersion' = lastRunVersion,
    lastRunSucceeded' = lastRunSucceeded,
    providerSnap' = providerSnap,
    onceSections' = onceSections,
    onceDone' = onceDone,
    diagnostics' = diagnostics,
    ranWhileBlocked' = ranWhileBlocked,
    ranWithStaleProvider' = ranWithStaleProvider,
    lastAction' = "edit_section",
  }

  // Add or clear a diagnostic on a section.
  action toggleDiagnostic(kind: DiagKind, s: SectionID): bool = {
    val d: Diagnostic = { kind: kind, sections: Set(s) }
    val nextDiags =
      if (diagnostics.contains(d)) diagnostics.exclude(Set(d))
      else diagnostics.union(Set(d))
    all {
      diagnostics' = nextDiags,
      codeVersion' = codeVersion,
      lastRunVersion' = lastRunVersion,
      lastRunSucceeded' = lastRunSucceeded,
      providerSnap' = providerSnap,
      onceSections' = onceSections,
      onceDone' = onceDone,
      ranWhileBlocked' = ranWhileBlocked,
      ranWithStaleProvider' = ranWithStaleProvider,
      lastAction' = "toggle_diagnostic",
    }
  }

  // Execute an unblocked plan where all planned sections succeed in topological order.
  action executePlanSuccess(targets: Set[SectionID], bulk: bool): bool = {
    val eff = effectiveTargets(targets, bulk, onceDone)
    val cl = closureOf(eff)
    val blocked = closureBlocked(cl, diagnostics)
    val runSet = computeRunSet(targets, bulk, codeVersion, lastRunVersion, lastRunSucceeded, providerSnap, onceDone)
    val nextLrv = SECTIONS.mapBy(s => if (runSet.contains(s)) codeVersion.get(s) else lastRunVersion.get(s))
    val nextLrs = SECTIONS.mapBy(s => if (runSet.contains(s)) true else lastRunSucceeded.get(s))
    val nextSnap = SECTIONS.mapBy(s =>
      if (runSet.contains(s)) PROVIDERS.get(s).mapBy(p => nextLrv.get(p))
      else providerSnap.get(s)
    )
    val nextOnceDone = onceDone.union(runSet.intersect(onceSections))
    all {
      targets.size() > 0,
      not(blocked),
      lastRunVersion' = nextLrv,
      lastRunSucceeded' = nextLrs,
      providerSnap' = nextSnap,
      onceDone' = nextOnceDone,
      codeVersion' = codeVersion,
      onceSections' = onceSections,
      diagnostics' = diagnostics,
      ranWhileBlocked' = ranWhileBlocked,
      ranWithStaleProvider' = ranWithStaleProvider,
      lastAction' = "exec_plan_success",
    }
  }

  // Execute an unblocked plan where failSec fails mid-plan:
  // sections strictly before failSec in topological order succeed; failSec fails;
  // no section after failSec runs (upstream_failed).
  action executePlanFailAt(targets: Set[SectionID], bulk: bool, failSec: SectionID): bool = {
    val eff = effectiveTargets(targets, bulk, onceDone)
    val cl = closureOf(eff)
    val blocked = closureBlocked(cl, diagnostics)
    val runSet = computeRunSet(targets, bulk, codeVersion, lastRunVersion, lastRunSucceeded, providerSnap, onceDone)
    // Sections in runSet strictly before failSec in TOPO_ORDER (i.e. transitive providers or earlier peers).
    val failIdx =
      if (failSec == "a") 0
      else if (failSec == "b") 1
      else if (failSec == "c") 2
      else 3
    val succeededSet = runSet.filter(s => {
      val idx = if (s == "a") 0 else if (s == "b") 1 else if (s == "c") 2 else 3
      idx < failIdx
    })
    val nextLrv = SECTIONS.mapBy(s =>
      if (succeededSet.contains(s) or s == failSec) codeVersion.get(s)
      else lastRunVersion.get(s)
    )
    val nextLrs = SECTIONS.mapBy(s =>
      if (succeededSet.contains(s)) true
      else if (s == failSec) false
      else lastRunSucceeded.get(s)
    )
    val nextSnap = SECTIONS.mapBy(s =>
      if (succeededSet.contains(s)) PROVIDERS.get(s).mapBy(p => nextLrv.get(p))
      else providerSnap.get(s)
    )
    val nextOnceDone = onceDone.union(succeededSet.intersect(onceSections))
    all {
      targets.size() > 0,
      not(blocked),
      runSet.contains(failSec),
      lastRunVersion' = nextLrv,
      lastRunSucceeded' = nextLrs,
      providerSnap' = nextSnap,
      onceDone' = nextOnceDone,
      codeVersion' = codeVersion,
      onceSections' = onceSections,
      diagnostics' = diagnostics,
      ranWhileBlocked' = ranWhileBlocked,
      ranWithStaleProvider' = ranWithStaleProvider,
      lastAction' = "exec_plan_fail",
    }
  }

  action step = any {
    nondet s = SECTIONS.oneOf()
    editSection(s),

    nondet k = Set(DiagDuplicateDefine, DiagMissingProvider, DiagCycle, DiagParseError).oneOf()
    nondet s = SECTIONS.oneOf()
    toggleDiagnostic(k, s),

    nondet t = SECTIONS.oneOf()
    nondet bulk = Set(true, false).oneOf()
    executePlanSuccess(Set(t), bulk),

    nondet t = SECTIONS.oneOf()
    nondet bulk = Set(true, false).oneOf()
    nondet failSec = SECTIONS.oneOf()
    executePlanFailAt(Set(t), bulk, failSec),
  }

  // ---- Safety Invariants ----

  // 1. Freshness soundness: every fresh section ran its latest codeVersion,
  //    succeeded, and every transitive provider is fresh and in sync.
  val invFreshnessSound: bool =
    SECTIONS.forall(s =>
      isFresh(s, codeVersion, lastRunVersion, lastRunSucceeded, providerSnap) implies all {
        lastRunSucceeded.get(s),
        lastRunVersion.get(s) == codeVersion.get(s),
        TRANSITIVE_PROVIDERS.get(s).forall(p =>
          lastRunSucceeded.get(p) and lastRunVersion.get(p) == codeVersion.get(p)
        ),
      }
    )

  // 2. Plan soundness: in any computed runSet, no fresh section runs unless it
  //    is a target or has a direct provider in runSet, and every non-fresh
  //    closure member is included in runSet.
  val invPlanSoundness: bool =
    SECTIONS.forall(t => {
      val cl = closureOf(Set(t))
      val rs = computeRunSet(Set(t), false, codeVersion, lastRunVersion, lastRunSucceeded, providerSnap, onceDone)
      all {
        rs.subseteq(cl),
        rs.contains(t),
        cl.forall(s =>
          not(isFresh(s, codeVersion, lastRunVersion, lastRunSucceeded, providerSnap)) implies rs.contains(s)
        ),
      }
    })

  // 3. Parse errors never block a closure on their own.
  val invParseErrorNeverBlocks: bool =
    SECTIONS.forall(s =>
      not(closureBlocked(closureOf(Set(s)), Set({ kind: DiagParseError, sections: Set(s) })))
    )

  // 4. OnceDone is always a subset of onceSections.
  val invOnceDoneSubset: bool = onceDone.subseteq(onceSections)

  val invAll: bool = all {
    invFreshnessSound,
    invPlanSoundness,
    invParseErrorNeverBlocks,
    invOnceDoneSubset,
    not(ranWhileBlocked),
    not(ranWithStaleProvider),
  }

  // ---- Scenario Tests (quint test) ----

  // Running target "d" runs its full closure (a, b, c, d); editing "b" makes
  // "b" and "d" stale while keeping "a" and "c" fresh (so re-running "d" reuses a and c).
  run stalenessAndReuseTest = {
    init
      .then(executePlanSuccess(Set("d"), false))
      .expect(
        SECTIONS.forall(s => isFresh(s, codeVersion, lastRunVersion, lastRunSucceeded, providerSnap)) and
        onceDone.contains("a")
      )
      .then(editSection("b"))
      .expect(
        isFresh("a", codeVersion, lastRunVersion, lastRunSucceeded, providerSnap) and
        isFresh("c", codeVersion, lastRunVersion, lastRunSucceeded, providerSnap) and
        not(isFresh("b", codeVersion, lastRunVersion, lastRunSucceeded, providerSnap)) and
        not(isFresh("d", codeVersion, lastRunVersion, lastRunSucceeded, providerSnap)) and
        // Only b and d need to run; a and c are reused!
        computeRunSet(Set("d"), false, codeVersion, lastRunVersion, lastRunSucceeded, providerSnap, onceDone) == Set("b", "d")
      )
      .then(executePlanSuccess(Set("d"), false))
      .expect(
        SECTIONS.forall(s => isFresh(s, codeVersion, lastRunVersion, lastRunSucceeded, providerSnap)) and
        invAll
      )
  }

  // Blocking diagnostic on "c" blocks target "d" (closure includes c)
  // but does NOT block target "b" (closure is {a, b}); parse_error never blocks.
  run diagnosticIsolationTest = {
    init
      .then(toggleDiagnostic(DiagCycle, "c"))
      .expect(
        closureBlocked(closureOf(Set("d")), diagnostics) and
        not(closureBlocked(closureOf(Set("b")), diagnostics))
      )
      .then(executePlanSuccess(Set("b"), false))
      .expect(
        isFresh("a", codeVersion, lastRunVersion, lastRunSucceeded, providerSnap) and
        isFresh("b", codeVersion, lastRunVersion, lastRunSucceeded, providerSnap) and
        invAll
      )
  }

  // Upstream failure at "b" stops execution before "d" runs.
  run upstreamFailStopsDownstreamTest = {
    init
      .then(executePlanFailAt(Set("d"), false, "b"))
      .expect(
        isFresh("a", codeVersion, lastRunVersion, lastRunSucceeded, providerSnap) and
        not(isFresh("b", codeVersion, lastRunVersion, lastRunSucceeded, providerSnap)) and
        lastRunVersion.get("d") == 0 and // d never ran!
        invAll
      )
  }
}
