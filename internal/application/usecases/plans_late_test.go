package usecases_test

import (
	"context"
	"errors"
	"strings"
	"testing"
	"time"

	"github.com/claudioed/dock-scheduling/internal/application/usecases"
	"github.com/claudioed/dock-scheduling/internal/application/views"
)

// policyOn declares the late-arrival policy of WH1 with the default booking settings.
func (e *env) policyOn(grace, after int) {
	e.t.Helper()
	_, err := e.svc.DeclareCalendarSettings(context.Background(), "WH1", views.SettingsView{
		MaxWindowMinutes: 240, SlotGranularityMinutes: 15, ArrivalToleranceMinutes: 15, NoShowGraceMinutes: 60,
		LateArrivalGraceMinutes: grace, NoShowAfterMinutes: after,
	})
	if err != nil {
		e.t.Fatal(err)
	}
}

func (e *env) late() (views.PlanView, error) {
	return e.svc.ProposeLateArrivalActions(context.Background(), usecases.LateArrivalCommand{SiteID: "WH1"})
}

func (e *env) mustLate() views.PlanView {
	e.t.Helper()
	v, err := e.late()
	if err != nil {
		e.t.Fatal(err)
	}
	return v
}

func (e *env) at(t time.Time) { e.clock.now = t }

func TestWithThePolicyOffNothingIsProposedHoweverLateAnAppointmentIs(t *testing.T) {
	e := newEnv(t)
	e.book(inboundCmd("D-IN", at8, at10))
	e.at(at8.Add(5 * time.Hour))
	v := e.mustLate()
	if v.Status != "NO_ACTION" || v.PlanID != "" || v.Kind != "LATE_ARRIVAL" || len(v.Rows) != 0 || !strings.Contains(v.Note, "OFF") {
		t.Fatalf("plan = %+v", v)
	}
	if _, err := e.svc.GetReschedulePlan(context.Background(), "plan-00000001-e89b-12d3-a456-426614174002"); err == nil {
		t.Fatal("a NO_ACTION answer stores nothing")
	}
}

func TestInsideTheGraceTheNextValidSlotIsProposedAndNothingMoves(t *testing.T) {
	e := newEnv(t)
	e.policyOn(30, 90)
	a := e.book(inboundCmd("D-IN", at8, at10))
	e.at(at8.Add(20 * time.Minute))
	events := len(e.eventNames())

	v := e.mustLate()
	if got := v.Kind + " " + v.Status + " " + hhmm(v.ExpiresAt); got != "LATE_ARRIVAL PROPOSED 09:20" || v.Trigger != nil {
		t.Fatalf("plan = %s, trigger %+v", got, v.Trigger)
	}
	if v.Summary != (views.PlanSummaryView{Rows: 1, Reschedule: 1}) {
		t.Fatalf("summary = %+v", v.Summary)
	}
	// 08:20 rounds up to 08:30 on the 15 minute grid; D-IN is busy with the late truck itself until 10:00, D-BOTH wins by code.
	wantRow(t, v, a, "1 RESCHEDULE D-IN 08:00-10:00 -> D-BOTH 08:30-10:30 PENDING v1")
	e.wantUntouched("D-IN", a)
	if len(e.eventNames()) != events {
		t.Fatal("a proposal must publish no event")
	}
}

func TestFromTheNoShowInstantTheCapacityIsProposedToBeFreedNotBefore(t *testing.T) {
	e := newEnv(t)
	e.policyOn(30, 90)
	a := e.book(inboundCmd("D-BOTH", at8, at9))

	for _, c := range []struct {
		now    time.Time
		action string
	}{
		{at8.Add(-time.Minute), "NO_ACTION"},     // not started
		{at8, "NO_ACTION"},                       // starts now: not late
		{at8.Add(31 * time.Minute), "NO_ACTION"}, // past the grace, before the no-show instant
		{at8.Add(89 * time.Minute), "NO_ACTION"},
	} {
		e.at(c.now)
		if v := e.mustLate(); v.Status != c.action {
			t.Errorf("at %s: %s, want %s (%+v)", hhmm(c.now), v.Status, c.action, v.Rows)
		}
	}
	e.at(at8.Add(90 * time.Minute))
	v := e.mustLate()
	wantRow(t, v, a, "1 MARK_NO_SHOW D-BOTH 08:00-09:00 ->  PENDING v1")
	if v.Summary != (views.PlanSummaryView{Rows: 1, NoShow: 1}) || v.Status != "PROPOSED" {
		t.Fatalf("plan = %+v", v)
	}
	if got := e.get(a); got.State != "BOOKED" || got.Version != 1 {
		t.Fatalf("a proposal must not mark the no-show: %+v", got)
	}
}

func TestAMixedPlanListsTheMovesThenTheNoShows(t *testing.T) {
	e := newEnv(t)
	e.policyOn(30, 0)
	gone := e.book(inboundCmd("D-IN", at8.Add(-time.Hour), at8, "ASN-2"))
	late := e.book(inboundCmd("D-BOTH", at9, at10, "ASN-3"))
	e.book(inboundCmd("D-BOTH2", at10, at12)) // not started: left alone
	e.at(at9.Add(10 * time.Minute))

	v := e.mustLate()
	// The grace is the no-show instant too (noShowAfterMinutes 0): 07:00 + 30 minutes is long over, 09:00 + 30 is not.
	// D-BOTH2 is busy from 10:00 (the appointment that has not started), D-IN is free from 08:00 (the no-show leaves it only on apply).
	wantRow(t, v, late, "1 RESCHEDULE D-BOTH 09:00-10:00 -> D-IN 09:15-10:15 PENDING v1")
	wantRow(t, v, gone, "2 MARK_NO_SHOW D-IN 07:00-08:00 ->  PENDING v1")
	if v.Summary != (views.PlanSummaryView{Rows: 2, Reschedule: 1, NoShow: 1}) {
		t.Fatalf("summary = %+v", v.Summary)
	}
}

func TestApplyingTheLatePlanMovesAndFreesAndStampsEveryFact(t *testing.T) {
	e := newEnv(t)
	e.policyOn(30, 0)
	gone := e.book(inboundCmd("D-IN", at8.Add(-time.Hour), at8, "ASN-2"))
	late := e.book(inboundCmd("D-BOTH", at9, at10, "ASN-3"))
	e.at(at9.Add(10 * time.Minute))
	v := e.mustLate()
	by, err := usecases.NewInitiator(usecases.ViaMCP, v.PlanID, "lead-7", "ops-agent")
	must(t, err)
	before := len(e.store.PublishedWire())

	done, err := e.svc.ApplyReschedulePlan(usecases.WithInitiator(context.Background(), by), v.PlanID)
	if err != nil {
		t.Fatal(err)
	}
	if done.Status != "APPLIED" || done.Summary.Applied != 2 || done.Summary.Failed != 0 {
		t.Fatalf("applied = %s %+v", done.Status, done.Summary)
	}
	if got := e.get(gone); got.State != "NO_SHOW" || got.Version != 2 {
		t.Fatalf("no-show = %+v", got)
	}
	if got := e.get(late); got.DoorCode != "D-BOTH2" || got.State != "BOOKED" || got.Version != 2 {
		t.Fatalf("moved = %+v", got)
	}
	facts := e.store.PublishedWire()[before:]
	want := `"initiated_by":{"via":"mcp","proposal_id":"` + v.PlanID + `","approved_by":"lead-7","agent_id":"ops-agent"}`
	if len(facts) != 2 || facts[0].Event != "DockAppointmentRescheduled" || facts[1].Event != "DockAppointmentNoShow" {
		t.Fatalf("facts = %+v", facts)
	}
	for _, f := range facts {
		if !strings.Contains(string(f.Data), want) {
			t.Errorf("%s does not carry %s: %s", f.Event, want, f.Data)
		}
	}
}

func TestANoShowRowFailsWhenThePolicyNoLongerSaysNoShow(t *testing.T) {
	for name, change := range map[string]func(e *env){
		"the policy was turned off": func(e *env) { e.policyOn(0, 0) },
		"the grace was widened":     func(e *env) { e.policyOn(120, 0) },
	} {
		t.Run(name, func(t *testing.T) {
			e := newEnv(t)
			e.policyOn(30, 0)
			gone := e.book(inboundCmd("D-IN", at8.Add(-time.Hour), at8))
			e.at(at9)
			v := e.mustLate()
			change(e)
			done, err := e.apply(v.PlanID)
			if err != nil {
				t.Fatal(err)
			}
			r := rowOf(t, done, gone)
			if r.Status != "FAILED" || !strings.Contains(r.Outcome, "no longer proposes a no-show") {
				t.Fatalf("row = %+v", r)
			}
			if got := e.get(gone); got.State != "BOOKED" || got.Version != 1 {
				t.Fatalf("nothing may change: %+v", got)
			}
		})
	}
}

func TestANoShowRowIsSkippedWhenTheAppointmentChangedSinceTheProposal(t *testing.T) {
	e := newEnv(t)
	e.policyOn(30, 0)
	gone := e.book(inboundCmd("D-IN", at8.Add(-time.Hour), at8))
	e.at(at9)
	v := e.mustLate()
	_, err := e.svc.ReportEta(context.Background(), usecases.EtaCommand{AppointmentID: gone, EtaAt: at9})
	must(t, err)
	done, err := e.apply(v.PlanID)
	if err != nil {
		t.Fatal(err)
	}
	if r := rowOf(t, done, gone); r.Status != "SKIPPED" {
		t.Fatalf("row = %+v", r)
	}
	if got := e.get(gone); got.State != "BOOKED" {
		t.Fatalf("appointment = %+v", got)
	}
}

func TestOnlyBookedAppointmentsOfTheSiteArePartOfTheLatePlan(t *testing.T) {
	e := newEnv(t)
	e.policyOn(30, 0)
	cancelled := e.book(inboundCmd("D-IN", at8.Add(-time.Hour), at8, "ASN-2"))
	_, err := e.svc.CancelAppointment(context.Background(), usecases.CancelCommand{AppointmentID: cancelled, Reason: "SITE_REQUEST"})
	must(t, err)
	e.at(at9)
	if v := e.mustLate(); v.Status != "NO_ACTION" || !strings.Contains(v.Note, "late") {
		t.Fatalf("plan = %+v", v)
	}
	if _, err := e.svc.ProposeLateArrivalActions(context.Background(), usecases.LateArrivalCommand{SiteID: "WH2"}); err != nil {
		t.Fatalf("another site: %v", err)
	}
}

func TestTheLatePlanRefusesWhatItCannotAnswer(t *testing.T) {
	e := newEnv(t)
	for _, h := range []int{-1, 337} {
		if _, err := e.svc.ProposeLateArrivalActions(context.Background(), usecases.LateArrivalCommand{SiteID: "WH1", HorizonHours: h}); !errors.Is(err, usecases.ErrInvalidPlanRequest) {
			t.Errorf("horizon %d: %v", h, err)
		}
	}
	if _, err := e.svc.ProposeLateArrivalActions(context.Background(), usecases.LateArrivalCommand{SiteID: " "}); err == nil {
		t.Error("a blank site must be refused")
	}
}

func TestADeclaredPolicyIsHeldToTheRuleOfTheSettings(t *testing.T) {
	e := newEnv(t)
	s := views.SettingsView{MaxWindowMinutes: 240, SlotGranularityMinutes: 15, ArrivalToleranceMinutes: 15, NoShowGraceMinutes: 60, LateArrivalGraceMinutes: 30, NoShowAfterMinutes: 20}
	if _, err := e.svc.DeclareCalendarSettings(context.Background(), "WH1", s); err == nil {
		t.Fatal("a no-show instant before the grace must be refused")
	}
	s.NoShowAfterMinutes = 45
	cal, err := e.svc.DeclareCalendarSettings(context.Background(), "WH1", s)
	if err != nil || cal.Settings.LateArrivalGraceMinutes != 30 || cal.Settings.NoShowAfterMinutes != 45 {
		t.Fatalf("calendar = %+v, %v", cal.Settings, err)
	}
	if def, err := e.svc.GetDockCalendar(context.Background(), "WH2"); err != nil || def.Settings.LateArrivalGraceMinutes != 0 || def.Settings.NoShowAfterMinutes != 0 {
		t.Fatalf("a site that never declared anything has the policy OFF: %+v, %v", def.Settings, err)
	}
}
