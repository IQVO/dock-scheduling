package dockplan_test

import (
	"errors"
	"reflect"
	"strings"
	"testing"
	"time"

	"github.com/claudioed/dock-scheduling/internal/domain/dockplan"
	"github.com/claudioed/dock-scheduling/internal/domain/shared"
)

const (
	planID = "plan-123e4567-e89b-12d3-a456-426614174000"
	ttl    = time.Hour
)

func rowMove(pos int) dockplan.Row {
	return dockplan.Row{
		Position: pos, AppointmentID: "appt-1", ExpectedVersion: 2, Action: dockplan.Reschedule,
		FromDoor: "D1", FromStart: hm(8, 0), FromEnd: hm(9, 0), ToDoor: "D2", ToStart: hm(10, 0), ToEnd: hm(11, 0),
	}
}

func rowNoShow(pos int) dockplan.Row {
	return dockplan.Row{Position: pos, AppointmentID: "appt-4", ExpectedVersion: 1, Action: dockplan.MarkNoShow, FromDoor: "D1", FromStart: hm(8, 0), FromEnd: hm(9, 0)}
}

func rowUnplaced(pos int) dockplan.Row {
	return dockplan.Row{Position: pos, AppointmentID: "appt-3", ExpectedVersion: 5, Action: dockplan.Unplaced, FromDoor: "D1", FromStart: hm(8, 0), FromEnd: hm(9, 0), Reason: dockplan.NoSlotInHorizon}
}

func newPlan(t *testing.T, rows ...dockplan.Row) *dockplan.Plan {
	t.Helper()
	trig := dockplan.Trigger{Door: "D1", From: hm(8, 0), To: hm(12, 0), ClosureID: "clo-x"}
	p, err := dockplan.New(planID, "WH1", dockplan.CapacityDrop, trig, rows, hm(6, 0), ttl)
	if err != nil {
		t.Fatal(err)
	}
	return p
}

func TestANewPlanIsProposedAtVersionOneAndExpiresAfterItsTTL(t *testing.T) {
	p := newPlan(t, rowMove(1), rowMove(2), rowUnplaced(3))
	if p.ID() != planID || p.SiteID() != "WH1" || p.Kind() != dockplan.CapacityDrop || p.Status() != dockplan.Proposed || p.Version() != 1 {
		t.Fatalf("plan = %+v", p.Snapshot())
	}
	if !p.CreatedAt().Equal(hm(6, 0)) || !p.ExpiresAt().Equal(hm(7, 0)) || !p.AppliedAt().IsZero() || p.Trigger().ClosureID != "clo-x" || p.Trigger().Door != "D1" {
		t.Fatalf("plan = %+v", p.Snapshot())
	}
	rows := p.Rows()
	if rows[0].Status != dockplan.RowPending || rows[1].Status != dockplan.RowPending || rows[2].Status != dockplan.RowNotPlanned {
		t.Fatalf("row statuses = %v %v %v", rows[0].Status, rows[1].Status, rows[2].Status)
	}
	rows[0].Status = dockplan.RowApplied
	if p.Rows()[0].Status != dockplan.RowPending {
		t.Fatal("Rows must return a copy")
	}
}

func TestNewRefusesWhatIsNotAPlan(t *testing.T) {
	trig := dockplan.Trigger{}
	bad := map[string]func() (*dockplan.Plan, error){
		"id": func() (*dockplan.Plan, error) {
			return dockplan.New("plan-1", "WH1", dockplan.CapacityDrop, trig, []dockplan.Row{rowMove(1)}, hm(6, 0), ttl)
		},
		"site": func() (*dockplan.Plan, error) {
			return dockplan.New(planID, "", dockplan.CapacityDrop, trig, []dockplan.Row{rowMove(1)}, hm(6, 0), ttl)
		},
		"kind": func() (*dockplan.Plan, error) {
			return dockplan.New(planID, "WH1", "X", trig, []dockplan.Row{rowMove(1)}, hm(6, 0), ttl)
		},
		"ttl": func() (*dockplan.Plan, error) {
			return dockplan.New(planID, "WH1", dockplan.LateArrival, trig, []dockplan.Row{rowMove(1)}, hm(6, 0), 0)
		},
		"now": func() (*dockplan.Plan, error) {
			return dockplan.New(planID, "WH1", dockplan.LateArrival, trig, []dockplan.Row{rowMove(1)}, time.Time{}, ttl)
		},
		"no rows": func() (*dockplan.Plan, error) {
			return dockplan.New(planID, "WH1", dockplan.LateArrival, trig, nil, hm(6, 0), ttl)
		},
		"position": func() (*dockplan.Plan, error) {
			return dockplan.New(planID, "WH1", dockplan.LateArrival, trig, []dockplan.Row{rowMove(2)}, hm(6, 0), ttl)
		},
		"second": func() (*dockplan.Plan, error) {
			return dockplan.New(planID, "WH1", dockplan.LateArrival, trig, []dockplan.Row{rowMove(1), rowMove(1)}, hm(6, 0), ttl)
		},
		"bad action": func() (*dockplan.Plan, error) {
			r := rowMove(1)
			r.Action = "X"
			return dockplan.New(planID, "WH1", dockplan.LateArrival, trig, []dockplan.Row{r}, hm(6, 0), ttl)
		},
	}
	for name, f := range bad {
		if p, err := f(); err == nil || p != nil {
			t.Errorf("%s: want a refusal, got %v", name, err)
		}
	}
	if _, err := dockplan.New("plan-1", "WH1", dockplan.CapacityDrop, trig, []dockplan.Row{rowMove(1)}, hm(6, 0), ttl); !errors.Is(err, dockplan.ErrInvalidPlanID) {
		t.Errorf("id error = %v", err)
	}
	if _, err := dockplan.New(planID, "WH1", dockplan.CapacityDrop, trig, nil, hm(6, 0), ttl); !errors.Is(err, dockplan.ErrInvalidPlan) {
		t.Errorf("rows error = %v", err)
	}
	if _, err := dockplan.New(planID, "", dockplan.CapacityDrop, trig, []dockplan.Row{rowMove(1)}, hm(6, 0), ttl); !errors.Is(err, shared.ErrInvalidSiteID) {
		t.Errorf("site error = %v", err)
	}
}

func TestEveryRowIsHeldToItsActionShape(t *testing.T) {
	mut := func(base func(int) dockplan.Row, f func(*dockplan.Row)) dockplan.Row {
		r := base(1)
		f(&r)
		return r
	}
	cases := map[string]dockplan.Row{
		"no appointment":           mut(rowMove, func(r *dockplan.Row) { r.AppointmentID = "" }),
		"version zero":             mut(rowMove, func(r *dockplan.Row) { r.ExpectedVersion = 0 }),
		"no from door":             mut(rowMove, func(r *dockplan.Row) { r.FromDoor = "" }),
		"no from start":            mut(rowMove, func(r *dockplan.Row) { r.FromStart = time.Time{} }),
		"from end not after start": mut(rowMove, func(r *dockplan.Row) { r.FromEnd = r.FromStart }),
		"move without door":        mut(rowMove, func(r *dockplan.Row) { r.ToDoor = "" }),
		"move without start":       mut(rowMove, func(r *dockplan.Row) { r.ToStart = time.Time{} }),
		"move end not after start": mut(rowMove, func(r *dockplan.Row) { r.ToEnd = r.ToStart }),
		"move with a reason":       mut(rowMove, func(r *dockplan.Row) { r.Reason = dockplan.NoSlotInHorizon }),
		"unplaced with a door":     mut(rowUnplaced, func(r *dockplan.Row) { r.ToDoor = "D2" }),
		"unplaced with a start":    mut(rowUnplaced, func(r *dockplan.Row) { r.ToStart = hm(9, 0) }),
		"unplaced with an end":     mut(rowUnplaced, func(r *dockplan.Row) { r.ToEnd = hm(9, 0) }),
		"unplaced no reason":       mut(rowUnplaced, func(r *dockplan.Row) { r.Reason = "" }),
		"unplaced odd reason":      mut(rowUnplaced, func(r *dockplan.Row) { r.Reason = "WHY" }),
		"no-show with a door":      mut(rowNoShow, func(r *dockplan.Row) { r.ToDoor = "D2" }),
		"no-show with a start":     mut(rowNoShow, func(r *dockplan.Row) { r.ToStart = hm(9, 0) }),
		"no-show with an end":      mut(rowNoShow, func(r *dockplan.Row) { r.ToEnd = hm(9, 0) }),
		"no-show with a reason":    mut(rowNoShow, func(r *dockplan.Row) { r.Reason = dockplan.NoSlotInHorizon }),
		"no-show no appointment":   mut(rowNoShow, func(r *dockplan.Row) { r.AppointmentID = "" }),
	}
	for name, r := range cases {
		if _, err := dockplan.New(planID, "WH1", dockplan.CapacityDrop, dockplan.Trigger{}, []dockplan.Row{r}, hm(6, 0), ttl); !errors.Is(err, dockplan.ErrInvalidPlan) {
			t.Errorf("%s: err = %v", name, err)
		}
	}
	if p, err := dockplan.New(planID, "WH1", dockplan.LateArrival, dockplan.Trigger{}, []dockplan.Row{rowNoShow(1)}, hm(6, 0), ttl); err != nil || p.Rows()[0].Status != dockplan.RowPending {
		t.Errorf("a no-show row is a pending action: %v", err)
	}
	for _, reason := range []dockplan.Reason{dockplan.NoDoorForDirection, dockplan.NoSlotInHorizon, dockplan.CarrierSuspended, dockplan.NotRescheduleable} {
		r := rowUnplaced(1)
		r.Reason = reason
		if _, err := dockplan.New(planID, "WH1", dockplan.CapacityDrop, dockplan.Trigger{}, []dockplan.Row{r}, hm(6, 0), ttl); err != nil {
			t.Errorf("reason %s refused: %v", reason, err)
		}
	}
}

func TestAPlanIsApplicableUntilItsExpiryInstantAndOnce(t *testing.T) {
	p := newPlan(t, rowMove(1))
	if err := p.CheckApplicable(hm(6, 59)); err != nil {
		t.Fatalf("before expiry: %v", err)
	}
	if err := p.CheckApplicable(hm(7, 0)); !errors.Is(err, dockplan.ErrPlanExpired) {
		t.Fatalf("at the expiry instant: %v", err)
	}
	if err := p.CheckApplicable(hm(9, 0)); !errors.Is(err, dockplan.ErrPlanExpired) {
		t.Fatalf("after expiry: %v", err)
	}
	if got := p.EffectiveStatus(hm(6, 59)); got != dockplan.Proposed {
		t.Fatalf("status before expiry = %s", got)
	}
	if got := p.EffectiveStatus(hm(7, 0)); got != dockplan.Expired {
		t.Fatalf("status at expiry = %s", got)
	}
	if err := p.Resolve(1, dockplan.RowApplied, "ok"); err != nil {
		t.Fatal(err)
	}
	if err := p.Complete(hm(6, 30)); err != nil {
		t.Fatal(err)
	}
	if p.Status() != dockplan.Applied || !p.AppliedAt().Equal(hm(6, 30)) || p.Version() != 2 {
		t.Fatalf("plan = %+v", p.Snapshot())
	}
	if err := p.CheckApplicable(hm(6, 31)); !errors.Is(err, dockplan.ErrPlanAlreadyApplied) {
		t.Fatalf("second apply: %v", err)
	}
	// An applied plan stays APPLIED forever, even past the expiry; and "already applied" wins over "expired".
	if got := p.EffectiveStatus(hm(23, 0)); got != dockplan.Applied {
		t.Fatalf("applied plan reads %s", got)
	}
	if err := p.CheckApplicable(hm(23, 0)); !errors.Is(err, dockplan.ErrPlanAlreadyApplied) {
		t.Fatalf("applied and past expiry: %v", err)
	}
	if err := p.Complete(hm(6, 40)); !errors.Is(err, dockplan.ErrPlanAlreadyApplied) {
		t.Fatalf("complete twice: %v", err)
	}
}

func TestCompleteNeedsEveryActionableRowResolvedAndNotExpired(t *testing.T) {
	p := newPlan(t, rowMove(1), rowUnplaced(2))
	if err := p.Complete(hm(6, 30)); !errors.Is(err, dockplan.ErrInvalidRowTransition) {
		t.Fatalf("a pending row: %v", err)
	}
	if err := p.Resolve(1, dockplan.RowSkipped, "changed"); err != nil {
		t.Fatal(err)
	}
	if err := p.Complete(hm(7, 0)); !errors.Is(err, dockplan.ErrPlanExpired) {
		t.Fatalf("expired: %v", err)
	}
	if err := p.Complete(hm(6, 30)); err != nil {
		t.Fatalf("an UNPLACED row never blocks the completion: %v", err)
	}
}

func TestARowIsResolvedOnceWithAnOutcomeStatus(t *testing.T) {
	p := newPlan(t, rowMove(1), rowUnplaced(2))
	for _, bad := range []struct {
		pos    int
		status dockplan.RowStatus
	}{{0, dockplan.RowApplied}, {3, dockplan.RowApplied}, {-1, dockplan.RowApplied}, {1, dockplan.RowPending}, {1, dockplan.RowNotPlanned}, {1, "X"}, {2, dockplan.RowApplied}} {
		if err := p.Resolve(bad.pos, bad.status, "x"); !errors.Is(err, dockplan.ErrInvalidRowTransition) {
			t.Errorf("Resolve(%d, %s) = %v", bad.pos, bad.status, err)
		}
	}
	if err := p.Resolve(1, dockplan.RowFailed, "door-double-booked: x"); err != nil {
		t.Fatal(err)
	}
	if r := p.Rows()[0]; r.Status != dockplan.RowFailed || r.Outcome != "door-double-booked: x" {
		t.Fatalf("row = %+v", r)
	}
	if err := p.Resolve(1, dockplan.RowApplied, "again"); !errors.Is(err, dockplan.ErrInvalidRowTransition) {
		t.Fatalf("second resolution: %v", err)
	}
	for _, st := range []dockplan.RowStatus{dockplan.RowApplied, dockplan.RowSkipped} {
		q := newPlan(t, rowMove(1))
		if err := q.Resolve(1, st, ""); err != nil {
			t.Errorf("%s: %v", st, err)
		}
	}
}

func TestSnapshotRoundTrips(t *testing.T) {
	p := newPlan(t, rowMove(1), rowMove(2), rowUnplaced(3))
	if err := p.Resolve(1, dockplan.RowApplied, "ok"); err != nil {
		t.Fatal(err)
	}
	if err := p.Resolve(2, dockplan.RowSkipped, "changed"); err != nil {
		t.Fatal(err)
	}
	if err := p.Complete(hm(6, 30)); err != nil {
		t.Fatal(err)
	}
	back, err := dockplan.Restore(p.Snapshot())
	if err != nil {
		t.Fatal(err)
	}
	if !reflect.DeepEqual(back.Snapshot(), p.Snapshot()) {
		t.Fatalf("round trip differs:\n%+v\n%+v", back.Snapshot(), p.Snapshot())
	}
	open, err := dockplan.Restore(newPlan(t, rowMove(1)).Snapshot())
	if err != nil || open.Status() != dockplan.Proposed || !open.AppliedAt().IsZero() {
		t.Fatalf("open plan: %+v %v", open, err)
	}
}

func TestRestoreRefusesACorruptRow(t *testing.T) {
	snap := func() dockplan.Snapshot { return newPlan(t, rowMove(1), rowUnplaced(2)).Snapshot() }
	appliedSnap := func() dockplan.Snapshot {
		p := newPlan(t, rowMove(1))
		_ = p.Resolve(1, dockplan.RowApplied, "")
		_ = p.Complete(hm(6, 30))
		return p.Snapshot()
	}
	cases := map[string]func(*dockplan.Snapshot){
		"id":                 func(s *dockplan.Snapshot) { s.ID = "x" },
		"site":               func(s *dockplan.Snapshot) { s.SiteID = "" },
		"kind":               func(s *dockplan.Snapshot) { s.Kind = "X" },
		"status":             func(s *dockplan.Snapshot) { s.Status = "X" },
		"expired is derived": func(s *dockplan.Snapshot) { s.Status = dockplan.Expired },
		"version":            func(s *dockplan.Snapshot) { s.Version = 0 },
		"expiry":             func(s *dockplan.Snapshot) { s.ExpiresAt = s.CreatedAt },
		"no rows":            func(s *dockplan.Snapshot) { s.Rows = nil },
		"applied at on open": func(s *dockplan.Snapshot) { s.AppliedAt = hm(6, 30) },
		"position":           func(s *dockplan.Snapshot) { s.Rows[1].Position = 5 },
		"row shape":          func(s *dockplan.Snapshot) { s.Rows[0].ToDoor = "" },
		"unplaced status":    func(s *dockplan.Snapshot) { s.Rows[1].Status = dockplan.RowPending },
		"actionable status":  func(s *dockplan.Snapshot) { s.Rows[0].Status = dockplan.RowNotPlanned },
		"odd status":         func(s *dockplan.Snapshot) { s.Rows[0].Status = "X" },
	}
	for name, f := range cases {
		s := snap()
		f(&s)
		if _, err := dockplan.Restore(s); err == nil {
			t.Errorf("%s: want a refusal", name)
		}
	}
	a := appliedSnap()
	a.AppliedAt = time.Time{}
	if _, err := dockplan.Restore(a); !errors.Is(err, dockplan.ErrInvalidPlan) {
		t.Errorf("applied without a time: %v", err)
	}
	a = appliedSnap()
	a.Rows[0].Status = dockplan.RowPending
	if _, err := dockplan.Restore(a); !errors.Is(err, dockplan.ErrInvalidPlan) || !strings.Contains(err.Error(), "pending") {
		t.Errorf("applied with a pending row: %v", err)
	}
	if _, err := dockplan.Restore(snap()); err != nil {
		t.Errorf("the control snapshot must restore: %v", err)
	}
	if _, err := dockplan.Restore(dockplan.Snapshot{ID: planID, SiteID: "WH1"}); !errors.Is(err, dockplan.ErrInvalidPlan) {
		t.Errorf("empty snapshot: %v", err)
	}
	s := snap()
	s.ID = "plan-xx"
	if _, err := dockplan.Restore(s); !errors.Is(err, dockplan.ErrInvalidPlanID) {
		t.Errorf("id error = %v", err)
	}
}

func TestAVersionOfOneIsTheSmallestAcceptedExpectedVersion(t *testing.T) {
	r := rowMove(1)
	r.ExpectedVersion = 1
	if _, err := dockplan.New(planID, "WH1", dockplan.CapacityDrop, dockplan.Trigger{}, []dockplan.Row{r}, hm(6, 0), ttl); err != nil {
		t.Fatalf("version 1: %v", err)
	}
}
