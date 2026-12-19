package dockplan_test

import (
	"errors"
	"fmt"
	"reflect"
	"testing"
	"time"

	"pgregory.net/rapid"

	"github.com/claudioed/dock-scheduling/internal/domain/dockplan"
)

// pmCoverage counts the command outcomes and the (effective) statuses a run reached.
type pmCoverage struct{ actions, states map[string]int }

func newPMCoverage() *pmCoverage {
	return &pmCoverage{actions: map[string]int{}, states: map[string]int{}}
}

// pmHarness drives one Plan against a model: the stored status, the row statuses and
// outcomes, the version, the applied instant and the expiry.
type pmHarness struct {
	p       *dockplan.Plan
	cov     *pmCoverage
	now     time.Time
	expires time.Time

	applied   bool
	appliedAt time.Time
	version   int64
	rows      []dockplan.RowStatus
	outcomes  []string
}

func (h *pmHarness) hit(a string) { h.cov.actions[a]++ }

// tick moves the caller's clock forward 0..20 minutes (a plan lives for 30..90 minutes).
func (h *pmHarness) tick(t *rapid.T) time.Time {
	h.now = h.now.Add(time.Duration(rapid.IntRange(0, 20).Draw(t, "tickMin")) * time.Minute)
	return h.now
}

func (h *pmHarness) unchanged(t *rapid.T, what string, before dockplan.Snapshot) {
	if after := h.p.Snapshot(); !reflect.DeepEqual(before, after) {
		t.Fatalf("%s: a refused command changed the plan\nbefore %+v\nafter  %+v", what, before, after)
	}
}

func pmRow(pos int, action dockplan.Action) dockplan.Row {
	r := dockplan.Row{
		Position: pos, AppointmentID: fmt.Sprintf("appt-%d", pos), ExpectedVersion: int64(pos), Action: action,
		FromDoor: "D1", FromStart: hm(8, 0), FromEnd: hm(9, 0),
	}
	switch action {
	case dockplan.Reschedule:
		r.ToDoor, r.ToStart, r.ToEnd = "D2", hm(10, 0), hm(11, 0)
	case dockplan.Unplaced:
		r.Reason = dockplan.NoSlotInHorizon
	}
	return r
}

var pmActions = []dockplan.Action{dockplan.Reschedule, dockplan.Reschedule, dockplan.MarkNoShow, dockplan.Unplaced}

func (h *pmHarness) Resolve(t *rapid.T) {
	pos := rapid.IntRange(0, len(h.rows)+1).Draw(t, "position")
	status := rapid.SampledFrom([]dockplan.RowStatus{
		dockplan.RowApplied, dockplan.RowFailed, dockplan.RowSkipped, dockplan.RowApplied, dockplan.RowFailed, dockplan.RowPending, dockplan.RowNotPlanned, "LOST",
	}).Draw(t, "status")
	outcome := rapid.SampledFrom([]string{"", "moved", "refused: door double booked"}).Draw(t, "outcome")
	before := h.p.Snapshot()
	err := h.p.Resolve(pos, status, outcome)
	legalStatus := status == dockplan.RowApplied || status == dockplan.RowFailed || status == dockplan.RowSkipped
	if pos < 1 || pos > len(h.rows) || h.rows[pos-1] != dockplan.RowPending || !legalStatus {
		h.hit("resolve-refused")
		if !errors.Is(err, dockplan.ErrInvalidRowTransition) {
			t.Fatalf("resolve row %d (of %d) to %s: %v, want ErrInvalidRowTransition", pos, len(h.rows), status, err)
		}
		h.unchanged(t, "resolve", before)
		return
	}
	h.hit("resolve")
	if err != nil {
		t.Fatalf("resolve row %d to %s: %v", pos, status, err)
	}
	h.rows[pos-1], h.outcomes[pos-1] = status, outcome
}

func (h *pmHarness) pending() bool {
	for _, s := range h.rows {
		if s == dockplan.RowPending {
			return true
		}
	}
	return false
}

func (h *pmHarness) Complete(t *rapid.T) {
	now := h.tick(t)
	before := h.p.Snapshot()
	err := h.p.Complete(now)
	var want error
	switch {
	case h.applied: // the already-applied check comes first
		want = dockplan.ErrPlanAlreadyApplied
	case !now.Before(h.expires):
		want = dockplan.ErrPlanExpired
	case h.pending():
		want = dockplan.ErrInvalidRowTransition
	}
	if want != nil {
		h.hit("complete-refused:" + fmt.Sprint(want))
		if !errors.Is(err, want) {
			t.Fatalf("complete at %v (expires %v, applied %v, rows %v): %v, want %v", now, h.expires, h.applied, h.rows, err, want)
		}
		h.unchanged(t, "complete", before)
		return
	}
	h.hit("complete")
	if err != nil {
		t.Fatalf("complete at %v: %v", now, err)
	}
	h.applied, h.appliedAt, h.version = true, now, h.version+1
}

// Observe is the read command: CheckApplicable and EffectiveStatus at the current clock.
func (h *pmHarness) Observe(t *rapid.T) {
	now := h.tick(t)
	h.hit("observe")
	err := h.p.CheckApplicable(now)
	want, status := error(nil), dockplan.Proposed
	switch {
	case h.applied:
		want, status = dockplan.ErrPlanAlreadyApplied, dockplan.Applied
	case !now.Before(h.expires):
		want, status = dockplan.ErrPlanExpired, dockplan.Expired
	}
	h.cov.states[string(status)]++
	if !errors.Is(err, want) || (want == nil && err != nil) {
		t.Fatalf("CheckApplicable at %v (expires %v, applied %v): %v, want %v", now, h.expires, h.applied, err, want)
	}
	if got := h.p.EffectiveStatus(now); got != status {
		t.Fatalf("EffectiveStatus at %v = %s, want %s", now, got, status)
	}
}

// check is the invariant: the plan reads as the model, no PENDING row survives an applied
// plan, and Restore(Snapshot()) rebuilds the same plan.
func (h *pmHarness) check(t *rapid.T) {
	p := h.p
	status := dockplan.Proposed
	if h.applied {
		status = dockplan.Applied
	}
	if p.Status() != status || p.Version() != h.version || !p.AppliedAt().Equal(h.appliedAt) || !p.ExpiresAt().Equal(h.expires) {
		t.Fatalf("plan %+v diverged from the model (status %s v%d applied at %v)", p.Snapshot(), status, h.version, h.appliedAt)
	}
	for i, r := range p.Rows() {
		if r.Status != h.rows[i] || r.Outcome != h.outcomes[i] || r.Position != i+1 {
			t.Fatalf("row %d %+v, model %s %q", i+1, r, h.rows[i], h.outcomes[i])
		}
		if h.applied && r.Status == dockplan.RowPending {
			t.Fatalf("row %d is PENDING in an applied plan", i+1)
		}
	}
	snap := p.Snapshot()
	back, err := dockplan.Restore(snap)
	if err != nil {
		t.Fatalf("Restore(Snapshot()) of a reachable plan: %v\n%+v", err, snap)
	}
	if !reflect.DeepEqual(snap, back.Snapshot()) {
		t.Fatalf("snapshot round trip changed the plan\nbefore %+v\nafter  %+v", snap, back.Snapshot())
	}
}

func runPlanModel(t *testing.T, cov *pmCoverage) {
	rapid.Check(t, func(t *rapid.T) {
		n := rapid.IntRange(1, 4).Draw(t, "rows")
		var rows []dockplan.Row
		var statuses []dockplan.RowStatus
		for i := 1; i <= n; i++ {
			a := rapid.SampledFrom(pmActions).Draw(t, "action")
			rows = append(rows, pmRow(i, a))
			if a == dockplan.Unplaced {
				statuses = append(statuses, dockplan.RowNotPlanned)
			} else {
				statuses = append(statuses, dockplan.RowPending)
			}
		}
		created := hm(6, 0)
		life := time.Duration(rapid.IntRange(30, 90).Draw(t, "ttlMin")) * time.Minute
		kind := rapid.SampledFrom([]dockplan.Kind{dockplan.CapacityDrop, dockplan.LateArrival}).Draw(t, "kind")
		p, err := dockplan.New(planID, "WH1", kind, dockplan.Trigger{}, rows, created, life)
		if err != nil {
			t.Fatalf("new plan %+v: %v", rows, err)
		}
		if p.Status() != dockplan.Proposed || p.Version() != 1 || !p.CreatedAt().Equal(created) || p.Kind() != kind || p.ID() != planID || p.SiteID() != "WH1" {
			t.Fatalf("new plan %+v, want PROPOSED v1 created at %v", p.Snapshot(), created)
		}
		h := &pmHarness{p: p, cov: cov, now: created, expires: created.Add(life), version: 1, rows: statuses, outcomes: make([]string, n)}
		h.check(t)
		t.Repeat(map[string]func(*rapid.T){"Resolve": h.Resolve, "Complete": h.Complete, "Observe": h.Observe, "": h.check})
	})
}

// TestPlanModelProp: every command of the Plan (Resolve, Complete and the CheckApplicable /
// EffectiveStatus observation), legal and illegal, against an independent model: a row is
// resolved once, from PENDING, to APPLIED, FAILED or SKIPPED only; Complete needs no pending
// row, refuses at or after the expiry and a second time (already-applied first); a refused
// command changes nothing; the version moves to 2 exactly once; EffectiveStatus reads EXPIRED
// for a PROPOSED plan at or past the expiry; every reachable plan survives Snapshot/Restore.
func TestPlanModelProp(t *testing.T) { runPlanModel(t, newPMCoverage()) }

// TestPlanModelPropCoverage: the generators run every command outcome and reach APPLIED and
// EXPIRED.
func TestPlanModelPropCoverage(t *testing.T) {
	cov := newPMCoverage()
	runPlanModel(t, cov)
	for _, a := range []string{
		"resolve", "resolve-refused", "complete", "observe", "complete-refused:" + dockplan.ErrPlanAlreadyApplied.Error(),
		"complete-refused:" + dockplan.ErrPlanExpired.Error(), "complete-refused:" + dockplan.ErrInvalidRowTransition.Error(),
	} {
		if cov.actions[a] == 0 {
			t.Errorf("command outcome %q never ran: %v", a, cov.actions)
		}
	}
	for _, s := range []dockplan.Status{dockplan.Applied, dockplan.Expired} {
		if cov.states[string(s)] == 0 {
			t.Errorf("status %s never reached: %v", s, cov.states)
		}
	}
}

// pmNewCase is one illegal proposal and the error New must answer with.
type pmNewCase struct {
	name string
	id   string
	site string
	kind dockplan.Kind
	rows []dockplan.Row
	ttl  time.Duration
	now  time.Time
	want error
}

func pmNewCases() []pmNewCase {
	ok := []dockplan.Row{pmRow(1, dockplan.Reschedule)}
	gap := []dockplan.Row{pmRow(1, dockplan.Reschedule), pmRow(3, dockplan.MarkNoShow)}
	noTarget := pmRow(1, dockplan.Reschedule)
	noTarget.ToDoor = ""
	noReason := pmRow(1, dockplan.Unplaced)
	noReason.Reason = ""
	noShowTarget := pmRow(1, dockplan.MarkNoShow)
	noShowTarget.ToDoor = "D2"
	noVersion := pmRow(1, dockplan.Reschedule)
	noVersion.ExpectedVersion = 0
	return []pmNewCase{
		{"bad id", "plan-1", "WH1", dockplan.CapacityDrop, ok, time.Hour, hm(6, 0), dockplan.ErrInvalidPlanID},
		{"bad kind", planID, "WH1", "SOMETIMES", ok, time.Hour, hm(6, 0), dockplan.ErrInvalidPlan},
		{"zero ttl", planID, "WH1", dockplan.CapacityDrop, ok, 0, hm(6, 0), dockplan.ErrInvalidPlan},
		{"no clock", planID, "WH1", dockplan.CapacityDrop, ok, time.Hour, time.Time{}, dockplan.ErrInvalidPlan},
		{"no rows", planID, "WH1", dockplan.CapacityDrop, nil, time.Hour, hm(6, 0), dockplan.ErrInvalidPlan},
		{"gap", planID, "WH1", dockplan.CapacityDrop, gap, time.Hour, hm(6, 0), dockplan.ErrInvalidPlan},
		{"no target", planID, "WH1", dockplan.CapacityDrop, []dockplan.Row{noTarget}, time.Hour, hm(6, 0), dockplan.ErrInvalidPlan},
		{"no reason", planID, "WH1", dockplan.CapacityDrop, []dockplan.Row{noReason}, time.Hour, hm(6, 0), dockplan.ErrInvalidPlan},
		{"no-show target", planID, "WH1", dockplan.LateArrival, []dockplan.Row{noShowTarget}, time.Hour, hm(6, 0), dockplan.ErrInvalidPlan},
		{"no version", planID, "WH1", dockplan.CapacityDrop, []dockplan.Row{noVersion}, time.Hour, hm(6, 0), dockplan.ErrInvalidPlan},
	}
}

// TestNewPlanRefusesIllegalProposalsProp: New refuses every illegal proposal with its typed
// error and no plan, whatever legal rows surround the broken one.
func TestNewPlanRefusesIllegalProposalsProp(t *testing.T) {
	rapid.Check(t, func(t *rapid.T) {
		c := rapid.SampledFrom(pmNewCases()).Draw(t, "case")
		p, err := dockplan.New(c.id, c.site, c.kind, dockplan.Trigger{}, c.rows, c.now, c.ttl)
		if p != nil || !errors.Is(err, c.want) {
			t.Fatalf("%s: New = %v, %v, want %v", c.name, p, err, c.want)
		}
	})
}
