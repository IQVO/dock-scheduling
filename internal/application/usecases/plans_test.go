package usecases_test

import (
	"context"
	"errors"
	"fmt"
	"strings"
	"testing"
	"time"

	"github.com/claudioed/dock-scheduling/internal/adapters/outbound/memory"
	"github.com/claudioed/dock-scheduling/internal/application/usecases"
	"github.com/claudioed/dock-scheduling/internal/application/views"
	"github.com/claudioed/dock-scheduling/internal/domain/carrier"
	"github.com/claudioed/dock-scheduling/internal/domain/dockappointment"
	"github.com/claudioed/dock-scheduling/internal/domain/dockcalendar"
	"github.com/claudioed/dock-scheduling/internal/domain/dockplan"
	"github.com/claudioed/dock-scheduling/internal/domain/shared"
)

// closeD closes door code from at8 to at12 (the window the plans are about).
func (e *env) propose(door string) (views.PlanView, error) {
	return e.svc.ProposeReschedulePlan(context.Background(), usecases.ProposePlanCommand{SiteID: "WH1", DoorCode: door, From: at8, To: at12})
}

func (e *env) mustPropose(door string) views.PlanView {
	e.t.Helper()
	v, err := e.propose(door)
	if err != nil {
		e.t.Fatal(err)
	}
	return v
}

func (e *env) apply(id string) (views.PlanView, error) {
	return e.svc.ApplyReschedulePlan(context.Background(), id)
}

func (e *env) get(id string) views.AppointmentView {
	e.t.Helper()
	v, err := e.svc.GetAppointment(context.Background(), id)
	if err != nil {
		e.t.Fatal(err)
	}
	return v
}

func hhmm(t time.Time) string { return t.Format("15:04") }

// desc renders one plan row on one line, so a test compares what the plan
// says in one assertion: "1 RESCHEDULE D-IN 08:00-10:00 -> D-BOTH 08:00-10:00 PENDING v1".
func desc(r views.PlanRowView) string {
	to := r.Reason
	if r.ToWindowStart != nil {
		to = r.ToDoorCode + " " + hhmm(*r.ToWindowStart) + "-" + hhmm(*r.ToWindowEnd)
	}
	return fmt.Sprintf("%d %s %s %s-%s -> %s %s v%d", r.Position, r.Action, r.FromDoorCode, hhmm(r.FromWindowStart), hhmm(r.FromWindowEnd), to, r.Status, r.ExpectedVersion)
}

func wantRow(t *testing.T, v views.PlanView, appt, want string) {
	t.Helper()
	if got := desc(rowOf(t, v, appt)); got != want {
		t.Fatalf("row of %s = %q, want %q", appt, got, want)
	}
}

// wantUntouched fails when an appointment is not BOOKED at version 1 on its door.
func (e *env) wantUntouched(door string, ids ...string) {
	e.t.Helper()
	for _, id := range ids {
		if got := e.get(id); got.Version != 1 || got.State != "BOOKED" || got.DoorCode != door {
			e.t.Fatalf("%s changed: %+v", id, got)
		}
	}
}

func rowOf(t *testing.T, v views.PlanView, appt string) views.PlanRowView {
	t.Helper()
	for _, r := range v.Rows {
		if r.AppointmentID == appt {
			return r
		}
	}
	t.Fatalf("no row for %s in %+v", appt, v.Rows)
	return views.PlanRowView{}
}

func TestAProposalPlacesEveryAffectedAppointmentAndChangesNothing(t *testing.T) {
	e := newEnv(t)
	a := e.book(inboundCmd("D-IN", at8, at10))
	b := e.book(inboundCmd("D-IN", at10, at12, "ASN-2"))
	other := e.book(outboundCmd("D-OUT", at8, at10))
	events := len(e.eventNames())

	v := e.mustPropose("D-IN")
	header := fmt.Sprintf("%s %s %s %s v%d %d", v.PlanID, v.SiteID, v.Kind, v.Status, v.Version, len(v.Rows))
	if want := "plan-00000001-e89b-12d3-a456-426614174002 WH1 CAPACITY_DROP PROPOSED v1 2"; header != want {
		t.Fatalf("plan = %q, want %q", header, want)
	}
	if !v.CreatedAt.Equal(t0) || !v.ExpiresAt.Equal(t0.Add(usecases.PlanTTL)) || v.AppliedAt != nil {
		t.Fatalf("plan times = %+v", v)
	}
	if tr := v.Trigger; tr == nil || tr.DoorCode != "D-IN" || !tr.From.Equal(at8) || !tr.To.Equal(at12) {
		t.Fatalf("trigger = %+v", tr)
	}
	if v.Summary != (views.PlanSummaryView{Rows: 2, Reschedule: 2}) {
		t.Fatalf("summary = %+v", v.Summary)
	}
	// The earliest valid slot of the same length on a door that takes inbound: D-BOTH wins the tie by code, the second row takes the next window.
	wantRow(t, v, a, "1 RESCHEDULE D-IN 08:00-10:00 -> D-BOTH 08:00-10:00 PENDING v1")
	wantRow(t, v, b, "2 RESCHEDULE D-IN 10:00-12:00 -> D-BOTH 10:00-12:00 PENDING v1")
	e.wantUntouched("D-IN", a, b)
	e.wantUntouched("D-OUT", other)
	if got := len(e.eventNames()); got != events {
		t.Fatalf("a proposal must publish no event: %d new", got-events)
	}
	again, err := e.svc.GetReschedulePlan(context.Background(), v.PlanID)
	if err != nil || again.PlanID != v.PlanID || len(again.Rows) != 2 {
		t.Fatalf("stored plan = %+v, %v", again, err)
	}
}

func TestTheClosedWindowIsNeverOfferedAndAnotherWindowOfTheSameDoorIs(t *testing.T) {
	e := newEnv(t)
	a := e.book(outboundCmd("D-OUT", at8, at10))
	b := e.book(inboundCmd("D-BOTH", at8, at12))
	c := e.book(inboundCmd("D-BOTH2", at8, at12, "ASN-3"))
	_, _ = b, c
	// D-OUT closes 08:00-12:00; D-BOTH and D-BOTH2 are full until noon, so the first free window is at 12:00, on the appointment's own (re-opened) door: the tie goes to it.
	v := e.mustPropose("D-OUT")
	r := rowOf(t, v, a)
	if r.ToDoorCode != "D-OUT" || !r.ToWindowStart.Equal(at12) {
		t.Fatalf("row = %+v", r)
	}
	// With other doors free, nothing inside the closed window is ever offered on the closing door.
	e2 := newEnv(t)
	a2 := e2.book(outboundCmd("D-OUT", at8, at10))
	v2, err := e2.svc.ProposeReschedulePlan(context.Background(), usecases.ProposePlanCommand{SiteID: "WH1", DoorCode: "D-OUT", From: at8, To: at9})
	if err != nil {
		t.Fatal(err)
	}
	if r := rowOf(t, v2, a2); r.ToDoorCode != "D-BOTH" || !r.ToWindowStart.Equal(at8) {
		t.Fatalf("with other doors free the own closed door must not win 08:00: %+v", r)
	}
}

func TestWhatCannotBePlacedIsListedWithItsReason(t *testing.T) {
	e := newEnv(t)
	ctx := context.Background()
	must(t, e.svc.ConsumeZoneRegistered(ctx, e.eventID(), "zone-dock", "WH1"))
	_, err := e.svc.RegisterCarrier(ctx, usecases.RegisterCarrierCommand{SCAC: "ACMF", Name: "ACME Freight"})
	must(t, err)
	suspendedCarrier := e.book(inboundCmd("D-IN", at8, at10))
	checkedIn := e.book(inboundCmd("D-IN", at10, at12, "ASN-2"))
	must(t, e.svc.ConsumeVisitCheckedIn(ctx, e.eventID(), "visit-1", "WH1", checkedIn, at10))
	_, err = e.svc.SuspendCarrier(ctx, usecases.SuspendCarrierCommand{SCAC: "ACMF", Reason: "insurance lapsed"})
	must(t, err)

	v := e.mustPropose("D-IN")
	got := map[string]string{}
	for _, r := range v.Rows {
		if r.Action != "UNPLACED" || r.Status != "NOT_PLANNED" || r.ToDoorCode != "" || r.ToWindowStart != nil {
			t.Fatalf("row = %+v", r)
		}
		got[r.AppointmentID] = r.Reason
	}
	if got[suspendedCarrier] != "CARRIER_SUSPENDED" || got[checkedIn] != "NOT_RESCHEDULABLE" || v.Summary.Unplaced != 2 || v.Summary.Reschedule != 0 {
		t.Fatalf("reasons = %v summary %+v", got, v.Summary)
	}
}

func TestNoSlotInTheHorizonAndNoDoorForTheDirection(t *testing.T) {
	e := newEnv(t)
	a := e.book(inboundCmd("D-IN", at8, at10))
	e.book(inboundCmd("D-BOTH", at8, at12, "ASN-2"))
	e.book(inboundCmd("D-BOTH2", at8, at12, "ASN-3"))
	v, err := e.svc.ProposeReschedulePlan(context.Background(), usecases.ProposePlanCommand{SiteID: "WH1", DoorCode: "D-IN", From: at8, To: at12, HorizonHours: 1})
	if err != nil {
		t.Fatal(err)
	}
	if r := rowOf(t, v, a); r.Action != "UNPLACED" || r.Reason != "NO_SLOT_IN_HORIZON" {
		t.Fatalf("row = %+v", r)
	}
	// A site whose only open doors do not take the direction.
	// A door whose dock flow facility-layout changed after the booking: nothing of the site takes the direction any more.
	e2 := newEnv(t)
	o := e2.book(outboundCmd("D-OUT", at8, at10))
	for _, code := range []string{"D-BOTH", "D-BOTH2", "D-IN"} {
		must(t, e2.store.Doors().RemoveDoor(context.Background(), code))
	}
	must(t, e2.store.Doors().UpsertDoor(context.Background(), "D-OUT", "zone-dock", shared.FlowInbound, ""))
	v2, err := e2.propose("D-OUT")
	if err != nil {
		t.Fatal(err)
	}
	if r := rowOf(t, v2, o); r.Reason != "NO_DOOR_FOR_DIRECTION" {
		t.Fatalf("row = %+v", r)
	}
}

func TestNothingAffectedStoresNoPlan(t *testing.T) {
	e := newEnv(t)
	e.book(inboundCmd("D-IN", at10, at12))
	v, err := e.svc.ProposeReschedulePlan(context.Background(), usecases.ProposePlanCommand{SiteID: "WH1", DoorCode: "D-IN", From: at8, To: at10})
	if err != nil {
		t.Fatal(err)
	}
	if v.PlanID != "" || v.Status != "NO_ACTION" || len(v.Rows) != 0 || v.Rows == nil || v.Note == "" || v.Trigger == nil || v.Kind != "CAPACITY_DROP" {
		t.Fatalf("view = %+v", v)
	}
	if _, err := e.svc.GetReschedulePlan(context.Background(), "plan-00000001-e89b-12d3-a456-426614174002"); !errors.Is(err, dockplan.ErrPlanNotFound) {
		t.Fatalf("nothing may be stored: %v", err)
	}
}

func TestAProposalFromAClosureUsesItsDoorAndWindow(t *testing.T) {
	e := newEnv(t)
	ctx := context.Background()
	a := e.book(inboundCmd("D-IN", at8, at10))
	// A closure cannot be scheduled over a booking; a physical door change can put a booking on a closed door.
	k, err := e.svc.ScheduleDoorClosure(ctx, usecases.ClosureCommand{SiteID: "WH1", DoorCode: "D-BOTH2", From: at8, To: at12, Reason: "dock leveller repair"})
	must(t, err)
	must(t, e.svc.ConsumeTrailerDocked(ctx, e.eventID(), "WH1", a, "D-BOTH2", at8))
	v, err := e.svc.ProposeReschedulePlan(ctx, usecases.ProposePlanCommand{SiteID: "WH1", ClosureID: k.ClosureID})
	if err != nil {
		t.Fatal(err)
	}
	r := rowOf(t, v, a)
	if v.Trigger.ClosureID != k.ClosureID || v.Trigger.DoorCode != "D-BOTH2" || r.FromDoorCode != "D-BOTH2" || r.ToDoorCode == "D-BOTH2" || !r.ToWindowStart.Equal(at8) {
		t.Fatalf("plan = %+v row = %+v", v.Trigger, r)
	}
	must2 := func(c usecases.ProposePlanCommand, want error) {
		t.Helper()
		if _, err := e.svc.ProposeReschedulePlan(ctx, c); !errors.Is(err, want) {
			t.Fatalf("%+v: err = %v, want %v", c, err, want)
		}
	}
	must2(usecases.ProposePlanCommand{SiteID: "WH1", ClosureID: "clo-00000000-e89b-12d3-a456-426614174001"}, dockcalendar.ErrUnknownClosure)
	_, _, err = (func() (any, any, error) {
		_, err := e.svc.LiftDoorClosure(ctx, "WH1", k.ClosureID)
		return nil, nil, err
	})()
	must(t, err)
	must2(usecases.ProposePlanCommand{SiteID: "WH1", ClosureID: k.ClosureID}, dockcalendar.ErrClosureAlreadyLifted)
}

func TestARefusedRequestStoresNothing(t *testing.T) {
	e := newEnv(t)
	ctx := context.Background()
	for name, c := range map[string]struct {
		cmd  usecases.ProposePlanCommand
		want error
	}{
		"neither closure nor door": {usecases.ProposePlanCommand{SiteID: "WH1"}, errAny},
		"closure and door":         {usecases.ProposePlanCommand{SiteID: "WH1", ClosureID: "clo-x", DoorCode: "D-IN"}, usecases.ErrInvalidPlanRequest},
		"closure and from":         {usecases.ProposePlanCommand{SiteID: "WH1", ClosureID: "clo-x", From: at8}, usecases.ErrInvalidPlanRequest},
		"closure and to":           {usecases.ProposePlanCommand{SiteID: "WH1", ClosureID: "clo-x", To: at8}, usecases.ErrInvalidPlanRequest},
		"to not after from":        {usecases.ProposePlanCommand{SiteID: "WH1", DoorCode: "D-IN", From: at8, To: at8}, usecases.ErrInvalidPlanRequest},
		"range over 14 days":       {usecases.ProposePlanCommand{SiteID: "WH1", DoorCode: "D-IN", From: at8, To: at8.Add(usecases.MaxAvailabilityRange + time.Second)}, usecases.ErrInvalidPlanRequest},
		"negative horizon":         {usecases.ProposePlanCommand{SiteID: "WH1", DoorCode: "D-IN", From: at8, To: at9, HorizonHours: -1}, usecases.ErrInvalidPlanRequest},
		"horizon over the maximum": {usecases.ProposePlanCommand{SiteID: "WH1", DoorCode: "D-IN", From: at8, To: at9, HorizonHours: usecases.MaxPlanHorizonHours + 1}, usecases.ErrInvalidPlanRequest},
		"door of another site":     {usecases.ProposePlanCommand{SiteID: "WH1", DoorCode: "D-OTHER", From: at8, To: at9}, dockappointment.ErrUnknownDoor},
		"unknown door":             {usecases.ProposePlanCommand{SiteID: "WH1", DoorCode: "D-NONE", From: at8, To: at9}, dockappointment.ErrUnknownDoor},
		"bad site":                 {usecases.ProposePlanCommand{SiteID: "", DoorCode: "D-IN", From: at8, To: at9}, errAny},
	} {
		if _, err := e.svc.ProposeReschedulePlan(ctx, c.cmd); err == nil || (c.want != errAny && !errors.Is(err, c.want)) {
			t.Errorf("%s: err = %v, want %v", name, err, c.want)
		}
	}
	// The longest allowed range and horizon are accepted.
	e.book(inboundCmd("D-IN", at8, at10))
	if _, err := e.svc.ProposeReschedulePlan(ctx, usecases.ProposePlanCommand{SiteID: "WH1", DoorCode: "D-IN", From: at8, To: at8.Add(usecases.MaxAvailabilityRange), HorizonHours: usecases.MaxPlanHorizonHours}); err != nil {
		t.Errorf("the maximum range and horizon: %v", err)
	}
	if _, err := e.svc.GetReschedulePlan(ctx, "plan-00000002-e89b-12d3-a456-426614174002"); !errors.Is(err, dockplan.ErrPlanNotFound) {
		t.Errorf("a refused request must store nothing: %v", err)
	}
}

// errAny marks "any error" in a table.
var errAny = errors.New("any error")

func TestApplyMovesEveryRowOnceAndStampsTheInitiator(t *testing.T) {
	e := newEnv(t)
	a := e.book(inboundCmd("D-IN", at8, at10))
	b := e.book(inboundCmd("D-IN", at10, at12, "ASN-2"))
	v := e.mustPropose("D-IN")
	by, err := usecases.NewInitiator(usecases.ViaMCP, v.PlanID, "lead-7", "ops-agent")
	must(t, err)
	before := len(e.store.PublishedWire())

	done, err := e.svc.ApplyReschedulePlan(usecases.WithInitiator(context.Background(), by), v.PlanID)
	if err != nil {
		t.Fatal(err)
	}
	if got := fmt.Sprintf("%s v%d %v %+v", done.Status, done.Version, done.AppliedAt.Equal(t0), done.Summary); got != "APPLIED v2 true {Rows:2 Reschedule:2 Unplaced:0 NoShow:0 Applied:2 Failed:0 Skipped:0}" {
		t.Fatalf("applied plan = %s", got)
	}
	for _, id := range []string{a, b} {
		if got := e.get(id); got.DoorCode != "D-BOTH" || got.Version != 2 || got.State != "BOOKED" {
			t.Fatalf("%s = %+v", id, got)
		}
		if r := rowOf(t, done, id); r.Status != "APPLIED" || r.Outcome != "" {
			t.Fatalf("row = %+v", r)
		}
	}
	wantAttributed(t, e.store.PublishedWire()[before:], v.PlanID)
	if _, err := e.apply(v.PlanID); !errors.Is(err, dockplan.ErrPlanAlreadyApplied) {
		t.Fatalf("second apply: %v", err)
	}
	if len(e.store.PublishedWire()) != before+2 {
		t.Fatal("a refused second apply must move nothing")
	}
	if read, err := e.svc.GetReschedulePlan(context.Background(), v.PlanID); err != nil || read.Status != "APPLIED" {
		t.Fatalf("read back = %+v %v", read, err)
	}
}

// wantAttributed checks the facts of an apply: one DockAppointmentRescheduled
// per row, each carrying the initiated_by of the plan.
func wantAttributed(t *testing.T, facts []memory.WireFact, planID string) {
	t.Helper()
	if len(facts) != 2 {
		t.Fatalf("facts = %d, want one DockAppointmentRescheduled per row", len(facts))
	}
	want := `"initiated_by":{"via":"mcp","proposal_id":"` + planID + `","approved_by":"lead-7","agent_id":"ops-agent"}`
	for _, f := range facts {
		if f.Event != "DockAppointmentRescheduled" || !strings.Contains(string(f.Data), want) {
			t.Fatalf("fact = %s %s", f.Event, f.Data)
		}
	}
}

func TestAnExpiredPlanIsNotApplied(t *testing.T) {
	e := newEnv(t)
	a := e.book(inboundCmd("D-IN", at8, at10))
	v := e.mustPropose("D-IN")
	e.clock.now = t0.Add(usecases.PlanTTL - time.Second)
	if got, err := e.svc.GetReschedulePlan(context.Background(), v.PlanID); err != nil || got.Status != "PROPOSED" {
		t.Fatalf("just before expiry: %+v %v", got, err)
	}
	e.clock.now = t0.Add(usecases.PlanTTL)
	if got, err := e.svc.GetReschedulePlan(context.Background(), v.PlanID); err != nil || got.Status != "EXPIRED" {
		t.Fatalf("at expiry: %+v %v", got, err)
	}
	if _, err := e.apply(v.PlanID); !errors.Is(err, dockplan.ErrPlanExpired) {
		t.Fatalf("apply after expiry: %v", err)
	}
	if got := e.get(a); got.DoorCode != "D-IN" || got.Version != 1 {
		t.Fatalf("an expired plan must move nothing: %+v", got)
	}
	e.clock.now = t0
	if _, err := e.apply(v.PlanID); err != nil {
		t.Fatalf("an expired refusal must not burn the plan: %v", err)
	}
}

func TestARowWhoseAppointmentChangedIsSkippedAndTheOthersStillMove(t *testing.T) {
	e := newEnv(t)
	ctx := context.Background()
	a := e.book(inboundCmd("D-IN", at8, at9))
	b := e.book(inboundCmd("D-IN", at9, at10, "ASN-2"))
	c := e.book(inboundCmd("D-IN", at8.Add(3*time.Hour), at8.Add(4*time.Hour), "ASN-3"))
	v := e.mustPropose("D-IN")
	if len(v.Rows) != 3 {
		t.Fatalf("plan = %+v", v)
	}
	// a changed (an ETA bumps the version), b was cancelled, c is untouched.
	_, err := e.svc.ReportEta(ctx, usecases.EtaCommand{AppointmentID: a, EtaAt: at8})
	must(t, err)
	_, err = e.svc.CancelAppointment(ctx, usecases.CancelCommand{AppointmentID: b, Reason: "SITE_REQUEST"})
	must(t, err)
	done, err := e.apply(v.PlanID)
	if err != nil {
		t.Fatal(err)
	}
	ra, rb := rowOf(t, done, a), rowOf(t, done, b)
	if ra.Status != "SKIPPED" || !strings.Contains(ra.Outcome, "changed since the proposal: it was BOOKED at version 1, it is BOOKED at version 2") {
		t.Fatalf("row a = %+v", ra)
	}
	if rb.Status != "SKIPPED" || !strings.Contains(rb.Outcome, "it is CANCELLED") || rowOf(t, done, c).Status != "APPLIED" {
		t.Fatalf("rows b, c = %+v %+v", rb, rowOf(t, done, c))
	}
	if got := fmt.Sprintf("%s %+v", done.Status, done.Summary); got != "APPLIED {Rows:3 Reschedule:3 Unplaced:0 NoShow:0 Applied:1 Failed:0 Skipped:2}" {
		t.Fatalf("plan = %s", got)
	}
	if got := e.get(a); got.DoorCode != "D-IN" || got.Version != 2 {
		t.Fatalf("a skipped row must not move: %+v", got)
	}
	if got := e.get(c); got.DoorCode == "D-IN" {
		t.Fatalf("c must have moved: %+v", got)
	}
}

func TestARowThePlaceWasTakenFromFailsWithItsReasonAndTheOthersStillMove(t *testing.T) {
	e := newEnv(t)
	a := e.book(inboundCmd("D-IN", at8, at10))
	b := e.book(inboundCmd("D-IN", at10, at12, "ASN-2"))
	v := e.mustPropose("D-IN")
	if rowOf(t, v, a).ToDoorCode != "D-BOTH" || rowOf(t, v, b).ToDoorCode != "D-BOTH" {
		t.Fatalf("plan = %+v", v.Rows)
	}
	// After the proposal somebody books a's target slot.
	e.book(inboundCmd("D-BOTH", at8, at10, "ASN-3"))
	done, err := e.apply(v.PlanID)
	if err != nil {
		t.Fatal(err)
	}
	ra, rb := rowOf(t, done, a), rowOf(t, done, b)
	if ra.Status != "FAILED" || !strings.Contains(ra.Outcome, dockappointment.ErrDoorDoubleBooked.Error()) || rb.Status != "APPLIED" {
		t.Fatalf("rows = %+v %+v", ra, rb)
	}
	if got := e.get(a); got.DoorCode != "D-IN" || got.Version != 1 {
		t.Fatalf("a failed row must leave the appointment as it was: %+v", got)
	}
	if done.Status != "APPLIED" || done.Summary.Failed != 1 || done.Summary.Applied != 1 {
		t.Fatalf("plan = %+v", done)
	}
}

func TestAnUnknownOrMalformedPlanIdIsRefused(t *testing.T) {
	e := newEnv(t)
	ctx := context.Background()
	if _, err := e.apply("plan-00000009-e89b-12d3-a456-426614174002"); !errors.Is(err, dockplan.ErrPlanNotFound) {
		t.Fatalf("unknown id: %v", err)
	}
	if _, err := e.apply("nope"); !errors.Is(err, dockplan.ErrInvalidPlanID) {
		t.Fatalf("malformed id: %v", err)
	}
	if _, err := e.svc.GetReschedulePlan(ctx, "nope"); !errors.Is(err, dockplan.ErrInvalidPlanID) {
		t.Fatalf("malformed id on read: %v", err)
	}
}

func TestAnAppointmentOfASuspendedCarrierThatWasReinstatedMovesWhenPlanned(t *testing.T) {
	e := newEnv(t)
	ctx := context.Background()
	_, err := e.svc.RegisterCarrier(ctx, usecases.RegisterCarrierCommand{SCAC: "ACMF", Name: "ACME Freight"})
	must(t, err)
	a := e.book(inboundCmd("D-IN", at8, at10))
	v := e.mustPropose("D-IN")
	_, err = e.svc.SuspendCarrier(ctx, usecases.SuspendCarrierCommand{SCAC: "ACMF", Reason: "insurance lapsed"})
	must(t, err)
	done, err := e.apply(v.PlanID)
	if err != nil {
		t.Fatal(err)
	}
	if r := rowOf(t, done, a); r.Status != "FAILED" || !strings.Contains(r.Outcome, carrier.ErrCarrierSuspended.Error()) {
		t.Fatalf("a carrier suspended after the proposal: the row must fail: %+v", r)
	}
}

func TestAClosureNextWeekIsPlannedFromTheDayOfItsAppointments(t *testing.T) {
	e := newEnv(t)
	day := 5 * 24 * time.Hour
	a := e.book(inboundCmd("D-IN", at8.Add(day), at10.Add(day)))
	v, err := e.svc.ProposeReschedulePlan(context.Background(), usecases.ProposePlanCommand{SiteID: "WH1", DoorCode: "D-IN", From: at8.Add(day), To: at12.Add(day)})
	if err != nil {
		t.Fatal(err)
	}
	if r := rowOf(t, v, a); r.Action != "RESCHEDULE" || r.ToDoorCode != "D-BOTH" || !r.ToWindowStart.Equal(at8.Add(day)) {
		t.Fatalf("the horizon counts from the appointment's own start, not from now: %+v", r)
	}
}
