// Package scheduler owns placement: it picks a worker for a fresh
// instance or replica and claims replicas for persistent instances.
// Runtime routing of already-bound work lives in the worker router.
//
// Membership is always the shared store: workers self-register over
// the signed control channel with an advertised endpoint, heartbeat
// every NodeTTL window, and the DB row — not any per-API config — is
// the authority every API replica agrees on. The shared HMAC key is
// the enrollment boundary; advertised endpoints are shape-validated
// before they are persisted and again before they are used.
package scheduler

import (
	"context"
	"crypto/sha256"
	"errors"
	"sort"
	"sync"
	"sync/atomic"
	"time"

	"calcside/internal/placement"
	"calcside/internal/runtime"
	"calcside/internal/store"
)

var errInternal = errors.New("scheduler: control failed")

const pageSize = 200

// Options configures the scheduler.
type Options struct {
	Store store.Store
	Now   func() time.Time
	// LeaseDuration is the replica lease granted by a claim or renewal.
	LeaseDuration time.Duration
	// NodeTTL is how long a node registration or heartbeat stays live.
	NodeTTL time.Duration
}

// Scheduler implements placement policy for dev instances and EP-0014
// persistent replicas.
type Scheduler struct {
	o Options

	rr atomic.Uint64

	reconcileMu sync.Mutex
	lastID      string
	// round rotates the rendezvous preference once per reconcile pass
	// so a budget-limited pass cannot starve the tail of the candidate
	// order when prefix nodes stay full or conflicting.
	round int
}

// New validates options.
func New(o Options) (*Scheduler, error) {
	if o.Store == nil {
		return nil, errors.New("scheduler: store required")
	}
	if o.Now == nil {
		o.Now = time.Now
	}
	if o.LeaseDuration <= 0 {
		o.LeaseDuration = 30 * time.Second
	}
	if o.NodeTTL <= 0 {
		o.NodeTTL = 45 * time.Second
	}
	if o.LeaseDuration >= o.NodeTTL {
		return nil, errors.New("scheduler: lease must be below node ttl")
	}
	return &Scheduler{o: o}, nil
}

// Nodes lists placement candidates: live registered workers (heartbeat
// unexpired) whose stored endpoint still validates. The shared store is
// the membership authority, so every API replica reads the same rows — a
// worker that registers through one API is eligible on all of them, and a
// dead heartbeat stops counting on the same DB deadline for every reader
// (each API observes expiry within its own clock and snapshot skew).
func (s *Scheduler) Nodes(ctx context.Context) ([]placement.NodeRef, error) {
	nodes, err := s.o.Store.ListServingNodes(ctx, s.o.Now())
	if err != nil {
		return nil, errInternal
	}
	refs := make([]placement.NodeRef, 0, len(nodes))
	for _, n := range nodes {
		if !validStoredAddr(n.Addr) {
			continue // defense in depth: a malformed row never routes
		}
		refs = append(refs, placement.NodeRef{NodeID: n.NodeID, BootID: n.BootID, Addr: n.Addr})
	}
	return refs, nil
}

// Pick chooses a worker for a fresh dev instance, round-robin over
// the live registered set.
func (s *Scheduler) Pick(ctx context.Context) (placement.NodeRef, error) {
	nodes, err := s.Nodes(ctx)
	if err != nil {
		return placement.NodeRef{}, err
	}
	if len(nodes) == 0 {
		return placement.NodeRef{}, runtime.Errf(runtime.ErrTooMany, "no live worker nodes")
	}
	return nodes[s.rr.Add(1)%uint64(len(nodes))], nil
}

// validStoredAddr re-checks a persisted endpoint's shape. Registration
// already canonicalized it; this guards rows written by older or
// foreign writers.
func validStoredAddr(addr string) bool {
	_, err := placement.NormalizeNodeAddr(addr)
	return err == nil
}

// LeaseDuration is the replica lease granted by a claim or renewal.
func (s *Scheduler) LeaseDuration() time.Duration { return s.o.LeaseDuration }

// NodeTTL is how long a node registration or heartbeat stays live.
func (s *Scheduler) NodeTTL() time.Duration { return s.o.NodeTTL }

func ctxErr(ctx context.Context, err error) error {
	if ctx.Err() != nil {
		return ctx.Err()
	}
	return err
}

// rendezvousKey orders nodes deterministically per instance so
// placement is stable across API and worker boots.
func rendezvousKey(instanceID, nodeID string) []byte {
	h := sha256.Sum256([]byte(instanceID + "\x00" + nodeID))
	return h[:]
}

// maxClaimAttempts bounds ClaimServingReplica calls in one reconcile
// pass so P instances × N workers cannot explode a single pass; the
// instance cursor still advances, so skipped nodes fill on later wraps.
const maxClaimAttempts = 200

// Reconcile is the scheduler pass: one process-local winner, CAS
// authority for cross-process races. Each enabled instance targets one
// prepared replica per live node — the pass fills every unblocked node,
// bounded by the attempt budget.
func (s *Scheduler) Reconcile(ctx context.Context) error {
	if !s.reconcileMu.TryLock() {
		return nil
	}
	defer s.reconcileMu.Unlock()
	round := s.round
	s.round++

	now := s.o.Now()
	nodes, err := s.o.Store.ListServingNodes(ctx, now)
	if err != nil {
		return errInternal
	}
	loads, err := s.o.Store.CountNodeServingReplicas(ctx, now)
	if err != nil {
		return errInternal
	}
	if loads == nil {
		loads = map[string]int{}
	}
	// Registered endpoints are already trusted — the shared key
	// enrolled them at registration — so the stored address is used
	// as-is after a defensive shape check. Draining nodes are never
	// eligible candidates.
	var candidates []*store.ServingNode
	for _, n := range nodes {
		if n.Draining || !n.HeartbeatUntil.After(now) || !validStoredAddr(n.Addr) {
			continue
		}
		candidates = append(candidates, n)
	}
	// One pass processes at most one 200-row page so reconcile work is
	// bounded; an empty tail page wraps the cursor once, then the next
	// pass resumes from the head.
	page, err := s.o.Store.ListPersistentInstances(ctx, s.lastID, pageSize)
	if err != nil {
		return errInternal
	}
	if len(page) == 0 && s.lastID != "" {
		s.lastID = ""
		page, err = s.o.Store.ListPersistentInstances(ctx, "", pageSize)
		if err != nil {
			return errInternal
		}
	}
	attempts := 0
	for _, inst := range page {
		if ctx.Err() != nil {
			return ctx.Err()
		}
		// Budget exhausted: stop BEFORE advancing the cursor so the
		// first unprocessed instance is resumed by the next pass.
		if attempts >= maxClaimAttempts {
			break
		}
		s.lastID = inst.ID
		if s.tenantSuspended(ctx, inst) {
			continue
		}
		if err := s.ensureReplicas(ctx, inst, candidates, loads, round, &attempts); err != nil {
			return ctxErr(ctx, err)
		}
	}
	return nil
}

type tenantSuspensionReader interface {
	GetUser(ctx context.Context, id string) (*store.User, error)
	GetWorkspace(ctx context.Context, id string) (*store.Workspace, error)
}

func (s *Scheduler) tenantSuspended(ctx context.Context, inst *store.PersistentInstance) bool {
	r, ok := s.o.Store.(tenantSuspensionReader)
	if !ok || inst == nil {
		return false
	}
	if inst.WorkspaceID != "" {
		if w, err := r.GetWorkspace(ctx, inst.WorkspaceID); err == nil && w.SuspendedAt != nil {
			return true
		}
	}
	if inst.UserID != "" {
		if u, err := r.GetUser(ctx, inst.UserID); err == nil && u.SuspendedAt != nil {
			return true
		}
	}
	return false
}

// targetReplicas returns the bounded [min, max] replica target for inst.
func targetReplicas(inst *store.PersistentInstance) (minR, maxR int) {
	minR = inst.MinReplicas
	if minR <= 0 {
		minR = store.DefaultMinReplicas
	}
	maxR = inst.MaxReplicas
	if maxR <= 0 {
		maxR = store.DefaultMaxReplicas
	}
	if maxR < minR {
		maxR = minR
	}
	return minR, maxR
}

// OrderedCandidatesByLoad returns eligible nodes ordered by least active
// replica load first, breaking ties deterministically by rendezvous key for
// instanceID (rotated by round only within equal load buckets when needed).
func OrderedCandidatesByLoad(instanceID string, nodes []*store.ServingNode, loads map[string]int, round int) []*store.ServingNode {
	if len(nodes) == 0 {
		return nil
	}
	ordered := make([]*store.ServingNode, 0, len(nodes))
	for _, n := range nodes {
		if n.Draining {
			continue
		}
		if loads[n.NodeID] >= n.Capacity {
			continue
		}
		ordered = append(ordered, n)
	}
	if len(ordered) == 0 {
		return nil
	}
	sort.Slice(ordered, func(i, j int) bool {
		li, lj := loads[ordered[i].NodeID], loads[ordered[j].NodeID]
		if li != lj {
			return li < lj
		}
		ki, kj := rendezvousKey(instanceID, ordered[i].NodeID), rendezvousKey(instanceID, ordered[j].NodeID)
		for x := range ki {
			if ki[x] != kj[x] {
				return ki[x] > kj[x]
			}
		}
		return ordered[i].NodeID < ordered[j].NodeID
	})
	// Rotate within each equal-load bucket by round so budget-limited passes
	// cannot starve the tail of an equal-load prefix when prefix nodes conflict.
	if round > 0 {
		for start := 0; start < len(ordered); {
			end := start + 1
			load := loads[ordered[start].NodeID]
			for end < len(ordered) && loads[ordered[end].NodeID] == load {
				end++
			}
			n := end - start
			if k := round % n; k > 0 {
				bucket := append([]*store.ServingNode(nil), ordered[start:end]...)
				copy(ordered[start:end-k], bucket[k:])
				copy(ordered[end-k:end], bucket[:k])
			}
			start = end
		}
	}
	return ordered
}

// OrderedCandidates returns nodes sorted by deterministic rendezvous
// order for instanceID, rotated by round so budget-limited passes do
// not starve tail candidates.
func OrderedCandidates(instanceID string, nodes []*store.ServingNode, round int) []*store.ServingNode {
	if len(nodes) == 0 {
		return nil
	}
	ordered := append([]*store.ServingNode(nil), nodes...)
	sort.Slice(ordered, func(i, j int) bool {
		ki, kj := rendezvousKey(instanceID, ordered[i].NodeID), rendezvousKey(instanceID, ordered[j].NodeID)
		for x := range ki {
			if ki[x] != kj[x] {
				return ki[x] > kj[x]
			}
		}
		return ordered[i].NodeID < ordered[j].NodeID
	})
	if k := round % len(ordered); k > 0 {
		ordered = append(ordered[k:], ordered[:k]...)
	}
	return ordered
}

// ClaimCandidate attempts a single replica claim for inst on node n at
// now, capping LeaseUntil at n.HeartbeatUntil. Returns (nil, nil) if
// the node's heartbeat is already expired at now.
func (s *Scheduler) ClaimCandidate(ctx context.Context, inst *store.PersistentInstance, n *store.ServingNode, expectedEpoch int64, now time.Time) (*store.ServingReplica, error) {
	until := now.Add(s.o.LeaseDuration)
	if until.After(n.HeartbeatUntil) {
		until = n.HeartbeatUntil
	}
	if !until.After(now) {
		return nil, nil
	}
	return s.o.Store.ClaimServingReplica(ctx, store.ServingReplicaClaim{
		InstanceID:      inst.ID,
		ReleaseID:       inst.ReleaseID,
		NodeID:          n.NodeID,
		BootID:          n.BootID,
		ReplicaID:       store.NewID(store.PrefixServingReplica),
		NodeIncarnation: n.Incarnation,
		Generation:      inst.Generation,
		ExpectedEpoch:   expectedEpoch,
		Now:             now,
		LeaseUntil:      until,
	})
}

// ensureReplicas places bounded replicas (up to inst's max_replicas target,
// default 2) on the least-loaded eligible non-draining workers with
// deterministic rendezvous tie-breaking. Adding new workers does not fan
// existing already-satisfied applications out into a full mesh.
func (s *Scheduler) ensureReplicas(ctx context.Context, inst *store.PersistentInstance, nodes []*store.ServingNode, loads map[string]int, round int, attempts *int) error {
	if !inst.Enabled || len(nodes) == 0 {
		return nil
	}
	now := s.o.Now()
	if inst.RetryAfter != nil && now.Before(*inst.RetryAfter) {
		return nil
	}
	_, maxR := targetReplicas(inst)
	// Unlocked snapshot of live leases: every nonterminal unexpired
	// row blocks its node — across generations, boots and releases —
	// matching the per-node block inside ClaimServingReplica.
	rows, err := s.o.Store.ListInstanceServingReplicas(ctx, inst.ID, now)
	if err != nil {
		return errInternal
	}
	eligibleByID := make(map[string]*store.ServingNode, len(nodes))
	for _, n := range nodes {
		if !n.Draining && n.HeartbeatUntil.After(now) {
			eligibleByID[n.NodeID] = n
		}
	}
	blocked := make(map[string]bool, len(rows))
	activeCount := 0
	for _, r := range rows {
		blocked[r.NodeID] = true
		if r.Generation == inst.Generation && r.ReleaseID == inst.ReleaseID && !r.Retiring {
			if n := eligibleByID[r.NodeID]; n != nil && n.BootID == r.BootID && n.Incarnation == r.NodeIncarnation {
				activeCount++
			}
		}
	}
	if activeCount >= maxR {
		return nil
	}
	need := maxR - activeCount
	ordered := OrderedCandidatesByLoad(inst.ID, nodes, loads, round)
	cur := inst
	expected := inst.LastEpoch
	placed := 0
	for _, n := range ordered {
		if placed >= need || *attempts >= maxClaimAttempts {
			break
		}
		if blocked[n.NodeID] {
			continue
		}
		if n.Draining || !n.HeartbeatUntil.After(now) || loads[n.NodeID] >= n.Capacity {
			continue
		}
		(*attempts)++
		rep, err := s.ClaimCandidate(ctx, cur, n, expected, now)
		if err == nil && rep == nil {
			continue
		}
		if err == nil {
			expected = rep.Epoch // chain the allocation for the next node
			loads[n.NodeID]++
			blocked[n.NodeID] = true
			placed++
			continue
		}
		if errors.Is(err, store.ErrNotFound) {
			return nil // instance vanished mid-pass
		}
		if !errors.Is(err, store.ErrConflict) {
			return errInternal
		}
		// CAS lost (peer claimed, node full/draining, backoff or stale epoch):
		// refresh the instance row and keep trying later candidates —
		// the next pass heals anything still skipped.
		fresh, gerr := s.o.Store.GetPersistentInstance(ctx, inst.WorkspaceID, inst.ID)
		if gerr != nil {
			if errors.Is(gerr, store.ErrNotFound) {
				return nil
			}
			return errInternal
		}
		if !fresh.Enabled || (fresh.RetryAfter != nil && now.Before(*fresh.RetryAfter)) {
			return nil
		}
		cur, expected = fresh, fresh.LastEpoch
	}
	return nil
}
