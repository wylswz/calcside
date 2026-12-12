package access

import (
	"fmt"
	"os"
	"path/filepath"
	"testing"
	"time"

	"calcside/internal/quintmbt"
)

// TestTenantGuardrailsMBT replays Quint-generated ITF traces from
// specs/quint/tenant_guardrails.qnt (atomic global/workspace quota admission,
// suspension revocation, invitation consent, active workspace selection, and
// workspace-scoped resource access) against the TenantGuardrailsDriver harness.
//
// As Phases 2 and 9 land TenantScope, active-workspace auth, transactional
// quota admission, suspension, and invitations, wire this driver to the real
// auth/access/gormstore implementations while keeping every trace assertion.
func TestTenantGuardrailsMBT(t *testing.T) {
	dir := os.Getenv("CALCSIDE_QUINT_GUARDRAILS_MBT_DIR")
	if dir == "" {
		dir = "testdata"
	}
	files, err := filepath.Glob(filepath.Join(dir, "tenant_guardrails_mbt_*.itf.json"))
	if err != nil {
		t.Fatal(err)
	}
	if len(files) == 0 {
		t.Fatalf("no tenant_guardrails_mbt_*.itf.json fixtures found in %s", dir)
	}
	for _, f := range files {
		t.Run(filepath.Base(f), func(t *testing.T) {
			tr, err := quintmbt.LoadTrace(f)
			if err != nil {
				t.Fatalf("LoadTrace: %v", err)
			}
			replayTenantGuardrailsTrace(t, tr)
		})
	}
}

type tgPrincipal struct {
	id       string
	userID   string
	kind     string // AuthSession | AuthAPIKey
	fixedWs  string
	activeWs string
}

type tgResource struct {
	id        string
	ownerUser string
	ownerWs   string
	alive     bool
	version   int64
}

type tgReservation struct {
	id         string
	userID     string
	wsID       string
	resourceID string
	status     string // ResvReserved | ResvCommitted | ResvAborted
}

type tgInvitation struct {
	id        string
	wsID      string
	invitee   string
	state     string // InvPending | InvAccepted | InvExpired | InvRevoked
	expiresAt time.Time
}

type tenantGuardrailsScaffold struct {
	clk           *quintmbt.FakeClock
	userQuota     int
	wsQuota       int
	inviteTTL     time.Duration
	userSuspended map[string]bool
	wsSuspended   map[string]bool
	members       map[string]bool // ws + "\x00" + user
	shares        map[string]bool // rid + "\x00" + user
	principals    map[string]tgPrincipal
	resources     map[string]tgResource
	reservations  map[string]tgReservation
	invitations   map[string]tgInvitation
	nextResvSeq   int64
	nextInvSeq    int64
}

func newTenantGuardrailsScaffold(clk *quintmbt.FakeClock) *tenantGuardrailsScaffold {
	s := &tenantGuardrailsScaffold{
		clk:           clk,
		userQuota:     2,
		wsQuota:       2,
		inviteTTL:     4 * time.Second,
		userSuspended: map[string]bool{"u1": false, "u2": false, "u3": false},
		wsSuspended:   map[string]bool{"ws1": false, "ws2": false, "ws3": false},
		members: map[string]bool{
			"ws1\x00u1": true,
			"ws2\x00u1": true,
			"ws3\x00u2": true,
		},
		shares: map[string]bool{},
		principals: map[string]tgPrincipal{
			"sess_u1":    {id: "sess_u1", userID: "u1", kind: "AuthSession", activeWs: "ws1"},
			"key_u1_ws1": {id: "key_u1_ws1", userID: "u1", kind: "AuthAPIKey", fixedWs: "ws1", activeWs: "ws1"},
			"sess_u2":    {id: "sess_u2", userID: "u2", kind: "AuthSession", activeWs: "ws3"},
			"sess_u3":    {id: "sess_u3", userID: "u3", kind: "AuthSession", activeWs: ""},
		},
		resources: map[string]tgResource{
			"r1": {id: "r1"},
			"r2": {id: "r2"},
			"r3": {id: "r3"},
			"r4": {id: "r4"},
		},
		reservations: map[string]tgReservation{},
		invitations:  map[string]tgInvitation{},
	}
	return s
}

func (s *tenantGuardrailsScaffold) userUsed(u string) int {
	n := 0
	for _, r := range s.resources {
		if r.alive && r.ownerUser == u {
			n++
		}
	}
	for _, rv := range s.reservations {
		if rv.status == "ResvReserved" && rv.userID == u {
			n++
		}
	}
	return n
}

func (s *tenantGuardrailsScaffold) wsUsed(ws string) int {
	n := 0
	for _, r := range s.resources {
		if r.alive && r.ownerWs == ws {
			n++
		}
	}
	for _, rv := range s.reservations {
		if rv.status == "ResvReserved" && rv.wsID == ws {
			n++
		}
	}
	return n
}

func (s *tenantGuardrailsScaffold) hasPendingResv(rid string) bool {
	for _, rv := range s.reservations {
		if rv.status == "ResvReserved" && rv.resourceID == rid {
			return true
		}
	}
	return false
}

func (s *tenantGuardrailsScaffold) ActivateWorkspace(pid, targetWs string) error {
	p, ok := s.principals[pid]
	if !ok || s.userSuspended[p.userID] || s.wsSuspended[targetWs] {
		return fmt.Errorf("activateWorkspace rejected")
	}
	if p.kind == "AuthAPIKey" {
		if targetWs != p.fixedWs {
			return fmt.Errorf("api key pinned to %s", p.fixedWs)
		}
	} else if !s.members[targetWs+"\x00"+p.userID] {
		return fmt.Errorf("not a member of %s", targetWs)
	}
	p.activeWs = targetWs
	s.principals[pid] = p
	return nil
}

func (s *tenantGuardrailsScaffold) TryReserveCreate(pid, rid string) (string, error) {
	p := s.principals[pid]
	ws := p.activeWs
	if ws == "" || s.userSuspended[p.userID] || s.wsSuspended[ws] || !s.members[ws+"\x00"+p.userID] {
		return "", fmt.Errorf("unauthorized reserve")
	}
	if s.resources[rid].alive || s.hasPendingResv(rid) {
		return "", fmt.Errorf("resource busy")
	}
	if s.userUsed(p.userID) >= s.userQuota || s.wsUsed(ws) >= s.wsQuota {
		return "", fmt.Errorf("quota exceeded")
	}
	s.nextResvSeq++
	id := fmt.Sprintf("rsv_%d", s.nextResvSeq)
	s.reservations[id] = tgReservation{
		id:         id,
		userID:     p.userID,
		wsID:       ws,
		resourceID: rid,
		status:     "ResvReserved",
	}
	return id, nil
}

func (s *tenantGuardrailsScaffold) CommitCreate(rvID string) error {
	rv, ok := s.reservations[rvID]
	if !ok || rv.status != "ResvReserved" || s.userSuspended[rv.userID] || s.wsSuspended[rv.wsID] || s.resources[rv.resourceID].alive {
		return fmt.Errorf("commit rejected")
	}
	rv.status = "ResvCommitted"
	s.reservations[rvID] = rv
	s.resources[rv.resourceID] = tgResource{
		id:        rv.resourceID,
		ownerUser: rv.userID,
		ownerWs:   rv.wsID,
		alive:     true,
		version:   1,
	}
	return nil
}

func (s *tenantGuardrailsScaffold) AbortCreate(rvID string) error {
	rv, ok := s.reservations[rvID]
	if !ok || rv.status != "ResvReserved" {
		return fmt.Errorf("abort rejected")
	}
	rv.status = "ResvAborted"
	s.reservations[rvID] = rv
	return nil
}

func (s *tenantGuardrailsScaffold) TryAdmitCreate(pid, rid string) error {
	p := s.principals[pid]
	ws := p.activeWs
	if ws == "" || s.userSuspended[p.userID] || s.wsSuspended[ws] || !s.members[ws+"\x00"+p.userID] {
		return fmt.Errorf("unauthorized admit")
	}
	if s.resources[rid].alive || s.hasPendingResv(rid) {
		return fmt.Errorf("resource busy")
	}
	if s.userUsed(p.userID) >= s.userQuota || s.wsUsed(ws) >= s.wsQuota {
		return fmt.Errorf("quota exceeded")
	}
	s.resources[rid] = tgResource{
		id:        rid,
		ownerUser: p.userID,
		ownerWs:   ws,
		alive:     true,
		version:   1,
	}
	return nil
}

func (s *tenantGuardrailsScaffold) DeleteResource(pid, rid string) error {
	p := s.principals[pid]
	r := s.resources[rid]
	if p.activeWs == "" || s.userSuspended[p.userID] || s.wsSuspended[p.activeWs] ||
		!s.members[p.activeWs+"\x00"+p.userID] || !r.alive || r.ownerWs != p.activeWs {
		return fmt.Errorf("delete rejected")
	}
	r.alive = false
	s.resources[rid] = r
	return nil
}

func (s *tenantGuardrailsScaffold) ScopedRead(pid, scopeWs, rid string) error {
	p := s.principals[pid]
	r := s.resources[rid]
	if s.userSuspended[p.userID] || s.wsSuspended[scopeWs] || !r.alive || r.ownerWs != scopeWs {
		return fmt.Errorf("scopedRead rejected")
	}
	okMember := scopeWs == p.activeWs && s.members[scopeWs+"\x00"+p.userID]
	okShare := p.kind == "AuthSession" && s.shares[rid+"\x00"+p.userID]
	if !okMember && !okShare {
		return fmt.Errorf("scopedRead forbidden")
	}
	return nil
}

func (s *tenantGuardrailsScaffold) ScopedWrite(pid, scopeWs, rid string) error {
	p := s.principals[pid]
	r := s.resources[rid]
	if s.userSuspended[p.userID] || s.wsSuspended[scopeWs] || scopeWs != p.activeWs ||
		!s.members[scopeWs+"\x00"+p.userID] || !r.alive || r.ownerWs != scopeWs {
		return fmt.Errorf("scopedWrite rejected")
	}
	r.version++
	s.resources[rid] = r
	return nil
}

func (s *tenantGuardrailsScaffold) GrantShare(pid, rid, targetUser string) error {
	p := s.principals[pid]
	r := s.resources[rid]
	if p.activeWs == "" || s.userSuspended[p.userID] || s.wsSuspended[p.activeWs] ||
		!s.members[p.activeWs+"\x00"+p.userID] || !r.alive || r.ownerWs != p.activeWs {
		return fmt.Errorf("grantShare rejected")
	}
	s.shares[rid+"\x00"+targetUser] = true
	return nil
}

func (s *tenantGuardrailsScaffold) SuspendUser(u string) error {
	if s.userSuspended[u] {
		return fmt.Errorf("already suspended")
	}
	s.userSuspended[u] = true
	for id, rv := range s.reservations {
		if rv.userID == u && rv.status == "ResvReserved" {
			rv.status = "ResvAborted"
			s.reservations[id] = rv
		}
	}
	return nil
}

func (s *tenantGuardrailsScaffold) RestoreUser(u string) error {
	if !s.userSuspended[u] {
		return fmt.Errorf("not suspended")
	}
	s.userSuspended[u] = false
	return nil
}

func (s *tenantGuardrailsScaffold) SuspendWorkspace(ws string) error {
	if s.wsSuspended[ws] {
		return fmt.Errorf("already suspended")
	}
	s.wsSuspended[ws] = true
	for id, rv := range s.reservations {
		if rv.wsID == ws && rv.status == "ResvReserved" {
			rv.status = "ResvAborted"
			s.reservations[id] = rv
		}
	}
	for rid, r := range s.resources {
		if r.alive && r.ownerWs == ws {
			r.alive = false
			s.resources[rid] = r
		}
	}
	return nil
}

func (s *tenantGuardrailsScaffold) RestoreWorkspace(ws string) error {
	if !s.wsSuspended[ws] {
		return fmt.Errorf("not suspended")
	}
	s.wsSuspended[ws] = false
	return nil
}

func (s *tenantGuardrailsScaffold) Invite(inviterPid, invitee string) (string, error) {
	p := s.principals[inviterPid]
	ws := p.activeWs
	if ws == "" || s.userSuspended[p.userID] || s.wsSuspended[ws] || !s.members[ws+"\x00"+p.userID] {
		return "", fmt.Errorf("invite rejected")
	}
	s.nextInvSeq++
	id := fmt.Sprintf("inv_%d", s.nextInvSeq)
	s.invitations[id] = tgInvitation{
		id:        id,
		wsID:      ws,
		invitee:   invitee,
		state:     "InvPending",
		expiresAt: s.clk.Now().Add(s.inviteTTL),
	}
	return id, nil
}

func (s *tenantGuardrailsScaffold) AcceptInvite(invID, actorUser string) error {
	inv, ok := s.invitations[invID]
	if !ok || inv.state != "InvPending" || !s.clk.Now().Before(inv.expiresAt) ||
		inv.invitee != actorUser || s.userSuspended[actorUser] || s.wsSuspended[inv.wsID] {
		return fmt.Errorf("acceptInvite rejected")
	}
	inv.state = "InvAccepted"
	s.invitations[invID] = inv
	s.members[inv.wsID+"\x00"+actorUser] = true
	return nil
}

func (s *tenantGuardrailsScaffold) ExpireInvite(invID string) error {
	inv, ok := s.invitations[invID]
	if !ok || inv.state != "InvPending" || s.clk.Now().Before(inv.expiresAt) {
		return fmt.Errorf("expireInvite rejected")
	}
	inv.state = "InvExpired"
	s.invitations[invID] = inv
	return nil
}

func (s *tenantGuardrailsScaffold) RevokeInvite(invID string) error {
	inv, ok := s.invitations[invID]
	if !ok || inv.state != "InvPending" {
		return fmt.Errorf("revokeInvite rejected")
	}
	inv.state = "InvRevoked"
	s.invitations[invID] = inv
	return nil
}

func replayTenantGuardrailsTrace(t *testing.T, tr *quintmbt.Trace) {
	t.Helper()
	t0 := time.Date(2026, 1, 1, 0, 0, 0, 0, time.UTC)
	clk := quintmbt.NewFakeClock(t0, time.Second)
	drv := newTenantGuardrailsScaffold(clk)
	resvMap := quintmbt.NewIDMap[int64, string]()
	invMap := quintmbt.NewIDMap[int64, string]()

	assertTenantGuardrailsState(t, drv, t0, clk.Now(), tr.States[0], resvMap, invMap)

	for idx := 1; idx < len(tr.States); idx++ {
		stVal := tr.States[idx]
		act, err := stVal.ActionTaken()
		if err != nil {
			t.Fatalf("state %d ActionTaken: %v", idx, err)
		}
		picks, err := stVal.NondetPicks()
		if err != nil {
			t.Fatalf("state %d NondetPicks: %v", idx, err)
		}

		switch act {
		case "tick":
			clk.Tick()
		case "activateWorkspace":
			pid := quintmbt.MustPickString(t, idx, picks, "pid")
			ws := quintmbt.MustPickString(t, idx, picks, "ws")
			if err := drv.ActivateWorkspace(pid, ws); err != nil {
				t.Fatalf("state %d ActivateWorkspace: %v", idx, err)
			}
		case "reserveCreate":
			pid := quintmbt.MustPickString(t, idx, picks, "pid")
			rid := quintmbt.MustPickString(t, idx, picks, "rid")
			id, err := drv.TryReserveCreate(pid, rid)
			if err != nil {
				t.Fatalf("state %d TryReserveCreate: %v", idx, err)
			}
			qNext := quintmbt.MustFieldInt64(t, tr.States[idx-1], "nextResvId")
			if err := resvMap.Bind(qNext, id); err != nil {
				t.Fatal(err)
			}
		case "commitCreate":
			qrv := quintmbt.MustPickInt64(t, idx, picks, "rvId")
			cid, _ := resvMap.Concrete(qrv)
			if err := drv.CommitCreate(cid); err != nil {
				t.Fatalf("state %d CommitCreate: %v", idx, err)
			}
		case "abortCreate":
			qrv := quintmbt.MustPickInt64(t, idx, picks, "rvId")
			cid, _ := resvMap.Concrete(qrv)
			if err := drv.AbortCreate(cid); err != nil {
				t.Fatalf("state %d AbortCreate: %v", idx, err)
			}
		case "admitCreate":
			pid := quintmbt.MustPickString(t, idx, picks, "pid")
			rid := quintmbt.MustPickString(t, idx, picks, "rid")
			if err := drv.TryAdmitCreate(pid, rid); err != nil {
				t.Fatalf("state %d TryAdmitCreate: %v", idx, err)
			}
		case "deleteResource":
			pid := quintmbt.MustPickString(t, idx, picks, "pid")
			rid := quintmbt.MustPickString(t, idx, picks, "rid")
			if err := drv.DeleteResource(pid, rid); err != nil {
				t.Fatalf("state %d DeleteResource: %v", idx, err)
			}
		case "scopedRead":
			pid := quintmbt.MustPickString(t, idx, picks, "pid")
			scopeWs := quintmbt.MustPickString(t, idx, picks, "scopeWs")
			rid := quintmbt.MustPickString(t, idx, picks, "rid")
			if err := drv.ScopedRead(pid, scopeWs, rid); err != nil {
				t.Fatalf("state %d ScopedRead: %v", idx, err)
			}
		case "scopedWrite":
			pid := quintmbt.MustPickString(t, idx, picks, "pid")
			scopeWs := quintmbt.MustPickString(t, idx, picks, "scopeWs")
			rid := quintmbt.MustPickString(t, idx, picks, "rid")
			if err := drv.ScopedWrite(pid, scopeWs, rid); err != nil {
				t.Fatalf("state %d ScopedWrite: %v", idx, err)
			}
		case "grantShare":
			pid := quintmbt.MustPickString(t, idx, picks, "pid")
			rid := quintmbt.MustPickString(t, idx, picks, "rid")
			u := quintmbt.MustPickString(t, idx, picks, "u")
			if err := drv.GrantShare(pid, rid, u); err != nil {
				t.Fatalf("state %d GrantShare: %v", idx, err)
			}
		case "suspendUser":
			u := quintmbt.MustPickString(t, idx, picks, "u")
			if err := drv.SuspendUser(u); err != nil {
				t.Fatalf("state %d SuspendUser: %v", idx, err)
			}
		case "restoreUser":
			u := quintmbt.MustPickString(t, idx, picks, "u")
			if err := drv.RestoreUser(u); err != nil {
				t.Fatalf("state %d RestoreUser: %v", idx, err)
			}
		case "suspendWorkspace":
			ws := quintmbt.MustPickString(t, idx, picks, "ws")
			if err := drv.SuspendWorkspace(ws); err != nil {
				t.Fatalf("state %d SuspendWorkspace: %v", idx, err)
			}
		case "restoreWorkspace":
			ws := quintmbt.MustPickString(t, idx, picks, "ws")
			if err := drv.RestoreWorkspace(ws); err != nil {
				t.Fatalf("state %d RestoreWorkspace: %v", idx, err)
			}
		case "invite":
			pid := quintmbt.MustPickString(t, idx, picks, "pid")
			u := quintmbt.MustPickString(t, idx, picks, "u")
			id, err := drv.Invite(pid, u)
			if err != nil {
				t.Fatalf("state %d Invite: %v", idx, err)
			}
			qNext := quintmbt.MustFieldInt64(t, tr.States[idx-1], "nextInviteId")
			if err := invMap.Bind(qNext, id); err != nil {
				t.Fatal(err)
			}
		case "acceptInvite":
			qinv := quintmbt.MustPickInt64(t, idx, picks, "invId")
			u := quintmbt.MustPickString(t, idx, picks, "u")
			cid, _ := invMap.Concrete(qinv)
			if err := drv.AcceptInvite(cid, u); err != nil {
				t.Fatalf("state %d AcceptInvite: %v", idx, err)
			}
		case "expireInvite":
			qinv := quintmbt.MustPickInt64(t, idx, picks, "invId")
			cid, _ := invMap.Concrete(qinv)
			if err := drv.ExpireInvite(cid); err != nil {
				t.Fatalf("state %d ExpireInvite: %v", idx, err)
			}
		case "revokeInvite":
			qinv := quintmbt.MustPickInt64(t, idx, picks, "invId")
			cid, _ := invMap.Concrete(qinv)
			if err := drv.RevokeInvite(cid); err != nil {
				t.Fatalf("state %d RevokeInvite: %v", idx, err)
			}
		default:
			t.Fatalf("state %d unknown action %q", idx, act)
		}

		assertTenantGuardrailsState(t, drv, t0, clk.Now(), stVal, resvMap, invMap)
	}
}

func assertTenantGuardrailsState(
	t *testing.T,
	drv *tenantGuardrailsScaffold,
	t0, now time.Time,
	qst quintmbt.State,
	resvMap *quintmbt.IDMap[int64, string],
	invMap *quintmbt.IDMap[int64, string],
) {
	t.Helper()
	qClock := quintmbt.MustFieldInt64(t, qst, "clock")
	wantNow := t0.Add(time.Duration(qClock) * time.Second)
	if !now.Equal(wantNow) {
		t.Fatalf("clock mismatch: got %v want %v", now, wantNow)
	}

	uSuspVal, _ := qst.Field("userSuspended")
	uSusp, _ := uSuspVal.AsMap()
	for _, e := range uSusp {
		u, _ := e.Key.AsString()
		b, _ := e.Value.AsBool()
		if drv.userSuspended[u] != b {
			t.Fatalf("userSuspended[%s]=%v want %v", u, drv.userSuspended[u], b)
		}
	}

	wsSuspVal, _ := qst.Field("wsSuspended")
	wsSusp, _ := wsSuspVal.AsMap()
	for _, e := range wsSusp {
		ws, _ := e.Key.AsString()
		b, _ := e.Value.AsBool()
		if drv.wsSuspended[ws] != b {
			t.Fatalf("wsSuspended[%s]=%v want %v", ws, drv.wsSuspended[ws], b)
		}
	}

	memVal, _ := qst.Field("members")
	mems, _ := memVal.AsMap()
	for _, e := range mems {
		tup, _ := e.Key.AsTuple()
		ws, _ := tup[0].AsString()
		u, _ := tup[1].AsString()
		b, _ := e.Value.AsBool()
		if drv.members[ws+"\x00"+u] != b {
			t.Fatalf("member(%s,%s)=%v want %v", ws, u, drv.members[ws+"\x00"+u], b)
		}
	}

	prVal, _ := qst.Field("principals")
	prs, _ := prVal.AsMap()
	for _, e := range prs {
		pid, _ := e.Key.AsString()
		rec, _ := e.Value.AsRecord()
		wantWs, _ := rec["activeWs"].AsString()
		if drv.principals[pid].activeWs != wantWs {
			t.Fatalf("principal %s activeWs=%q want %q", pid, drv.principals[pid].activeWs, wantWs)
		}
	}

	resVal, _ := qst.Field("resources")
	ress, _ := resVal.AsMap()
	for _, e := range ress {
		rid, _ := e.Key.AsString()
		rec, _ := e.Value.AsRecord()
		qAlive, _ := rec["alive"].AsBool()
		qWs, _ := rec["ownerWs"].AsString()
		qVer, _ := rec["version"].AsInt64()
		got := drv.resources[rid]
		if got.alive != qAlive || got.ownerWs != qWs || got.version != qVer {
			t.Fatalf("resource %s mismatch: got=%+v want=(alive=%v ws=%q ver=%d)", rid, got, qAlive, qWs, qVer)
		}
	}

	rvVal, _ := qst.Field("reservations")
	rvs, _ := rvVal.AsMap()
	for _, e := range rvs {
		qrv, _ := e.Key.AsInt64()
		rec, _ := e.Value.AsRecord()
		qSt, _, _ := rec["status"].AsVariant()
		cid, ok := resvMap.Concrete(qrv)
		if !ok {
			t.Fatalf("unmapped reservation %d", qrv)
		}
		if drv.reservations[cid].status != qSt {
			t.Fatalf("reservation %d status=%s want %s", qrv, drv.reservations[cid].status, qSt)
		}
	}

	ivVal, _ := qst.Field("invitations")
	ivs, _ := ivVal.AsMap()
	for _, e := range ivs {
		qinv, _ := e.Key.AsInt64()
		rec, _ := e.Value.AsRecord()
		qSt, _, _ := rec["state"].AsVariant()
		cid, ok := invMap.Concrete(qinv)
		if !ok {
			t.Fatalf("unmapped invitation %d", qinv)
		}
		if drv.invitations[cid].state != qSt {
			t.Fatalf("invitation %d state=%s want %s", qinv, drv.invitations[cid].state, qSt)
		}
	}
}
