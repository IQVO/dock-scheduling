package mcp_test

import (
	"context"
	"fmt"
	"strings"
	"testing"
	"time"

	"github.com/claudioed/dock-scheduling/internal/application/usecases"
	"github.com/claudioed/dock-scheduling/internal/application/views"
)

type planResult struct {
	PlanID    *string `json:"planId"`
	SiteID    string  `json:"siteId"`
	Kind      string  `json:"kind"`
	Status    string  `json:"status"`
	ExpiresAt *string `json:"expiresAt"`
	Note      *string `json:"note"`
	Summary   struct {
		Rows, Reschedule, Unplaced, NoShow, Applied, Failed, Skipped int
	} `json:"summary"`
	Trigger *struct {
		DoorCode  string  `json:"doorCode"`
		ClosureID *string `json:"closureId"`
	} `json:"trigger"`
	Rows []struct {
		Position      int    `json:"position"`
		AppointmentID string `json:"appointmentId"`
		Action        string `json:"action"`
		Status        string `json:"status"`
		From          struct {
			DoorCode string `json:"doorCode"`
		} `json:"from"`
		To *struct {
			DoorCode    string `json:"doorCode"`
			WindowStart string `json:"windowStart"`
		} `json:"to"`
		Reason  *string `json:"reason"`
		Outcome *string `json:"outcome"`
	} `json:"rows"`
}

type applyResult struct {
	Plan        planResult `json:"plan"`
	InitiatedBy struct {
		Via        string `json:"via"`
		ProposalID string `json:"proposalId"`
		ApprovedBy string `json:"approvedBy"`
		AgentID    string `json:"agentId"`
	} `json:"initiatedBy"`
	Replayed bool `json:"replayed"`
}

func proposeArgs(door string) map[string]any {
	return map[string]any{"siteId": "WH1", "doorCode": door, "from": at8.Format(time.RFC3339), "to": at12.Format(time.RFC3339)}
}

// seedClosedDoor books an inbound visit on D-IN and returns its id.
func seedClosedDoor(h *harness) string {
	return h.seedBooking(usecases.BookCommand{
		DoorCode: "D-IN", Direction: "INBOUND", Carrier: "ACME Freight", WindowStart: at8, WindowEnd: at10, ASNNumbers: []string{"ASN-1"},
	})
}

func TestProposeReschedulePlanStoresOnePlanAndChangesNothing(t *testing.T) {
	h := newHarness(t)
	id := seedClosedDoor(h)
	var p planResult
	h.ok("propose_reschedule_plan", proposeArgs("D-IN"), &p)
	if p.PlanID == nil || p.ExpiresAt == nil {
		t.Fatalf("plan = %+v", p)
	}
	head := fmt.Sprintf("%s %s %s %s", *p.PlanID, p.Kind, p.Status, *p.ExpiresAt)
	if want := planN(1) + " CAPACITY_DROP PROPOSED " + t0.Add(time.Hour).Format(time.RFC3339); head != want {
		t.Fatalf("plan = %q, want %q", head, want)
	}
	if len(p.Rows) != 1 {
		t.Fatalf("rows = %+v", p.Rows)
	}
	wantFirstRow(t, p, id)
	var got apptOut
	h.ok("get_appointment", map[string]any{"appointmentId": id}, &got)
	if got.DoorCode != "D-IN" || got.Version != 1 {
		t.Fatalf("a proposal moved the appointment: %+v", got)
	}
	if len(h.svc.initiators) != 0 || len(h.eventNames()) != 1 {
		t.Fatalf("a proposal is no write: %v %v", h.svc.initiators, h.eventNames())
	}
}

func TestProposeWithNothingAffectedAnswersNoAction(t *testing.T) {
	h := newHarness(t)
	var p planResult
	h.ok("propose_reschedule_plan", proposeArgs("D-IN"), &p)
	if p.PlanID != nil || p.Status != "NO_ACTION" || p.Note == nil || len(p.Rows) != 0 || p.Rows == nil {
		t.Fatalf("plan = %+v", p)
	}
}

func TestProposeRefusesWhatItCannotAnswer(t *testing.T) {
	h := newHarness(t)
	bad := proposeArgs("D-IN")
	bad["from"] = "tomorrow"
	if msg := h.fail("propose_reschedule_plan", bad); !strings.HasPrefix(msg, "invalid-argument:") {
		t.Errorf("bad from: %s", msg)
	}
	bad = proposeArgs("D-IN")
	bad["to"] = "later"
	if msg := h.fail("propose_reschedule_plan", bad); !strings.HasPrefix(msg, "invalid-argument:") {
		t.Errorf("bad to: %s", msg)
	}
	if msg := h.fail("propose_reschedule_plan", map[string]any{"siteId": ""}); !strings.HasPrefix(msg, "invalid-argument:") {
		t.Errorf("no site: %s", msg)
	}
	if msg := h.fail("propose_reschedule_plan", map[string]any{"siteId": "WH1"}); !strings.HasPrefix(msg, "invalid-door-code:") {
		t.Errorf("neither closure nor door: %s", msg)
	}
	both := proposeArgs("D-IN")
	both["closureId"] = "clo-00000001-e89b-12d3-a456-426614174001"
	if msg := h.fail("propose_reschedule_plan", both); !strings.HasPrefix(msg, "invalid-plan-request:") {
		t.Errorf("closure and door: %s", msg)
	}
	if msg := h.fail("propose_reschedule_plan", map[string]any{"siteId": "WH1", "closureId": "clo-00000001-e89b-12d3-a456-426614174001"}); !strings.HasPrefix(msg, "unknown-closure:") {
		t.Errorf("unknown closure: %s", msg)
	}
	if msg := h.fail("propose_reschedule_plan", proposeArgs("D-NONE")); !strings.HasPrefix(msg, "unknown-door:") {
		t.Errorf("unknown door: %s", msg)
	}
}

func TestApplyReschedulePlanMovesTheAppointmentsAndAttributesThem(t *testing.T) {
	h := newHarness(t)
	id := seedClosedDoor(h)
	var p planResult
	h.ok("propose_reschedule_plan", proposeArgs("D-IN"), &p)
	args := map[string]any{"planId": *p.PlanID, "idempotencyKey": "apply-1", "approvedBy": "lead-7", "agentId": "ops-agent"}
	var r applyResult
	h.ok("apply_reschedule_plan", args, &r)
	if r.Plan.Status != "APPLIED" || r.Plan.Summary.Applied != 1 || r.Replayed || r.Plan.Rows[0].Status != "APPLIED" {
		t.Fatalf("apply = %+v", r)
	}
	// The proposal id defaults to the plan id so the events say which plan moved them.
	by := r.InitiatedBy
	if got := strings.Join([]string{by.Via, by.ProposalID, by.ApprovedBy, by.AgentID}, "|"); got != "mcp|"+*p.PlanID+"|lead-7|ops-agent" {
		t.Fatalf("initiatedBy = %s", got)
	}
	if in := h.svc.initiators[len(h.svc.initiators)-1]; in.ProposalID() != *p.PlanID || in.ApprovedBy() != "lead-7" {
		t.Fatalf("initiator in the use case context = %+v", in)
	}
	var got apptOut
	h.ok("get_appointment", map[string]any{"appointmentId": id}, &got)
	if got.DoorCode != "D-BOTH" || got.Version != 2 {
		t.Fatalf("appointment = %+v", got)
	}
	if names := h.eventNames(); len(names) != 2 || names[1] != "DockAppointmentRescheduled" {
		t.Fatalf("events = %v", names)
	}
	// The same key and plan replays the stored answer and moves nothing more.
	var again applyResult
	h.ok("apply_reschedule_plan", args, &again)
	if !again.Replayed || again.Plan.Status != "APPLIED" || len(h.eventNames()) != 2 {
		t.Fatalf("replay = %+v, events %v", again, h.eventNames())
	}
}

func TestApplyKeepsACallerSuppliedProposalID(t *testing.T) {
	h := newHarness(t)
	seedClosedDoor(h)
	var p planResult
	h.ok("propose_reschedule_plan", proposeArgs("D-IN"), &p)
	var r applyResult
	h.ok("apply_reschedule_plan", map[string]any{"planId": *p.PlanID, "idempotencyKey": "apply-2", "proposalId": "ticket-9"}, &r)
	if r.InitiatedBy.ProposalID != "ticket-9" {
		t.Fatalf("initiatedBy = %+v", r.InitiatedBy)
	}
}

func TestApplyRefusesASecondApplyAnExpiredPlanAndAnUnknownOne(t *testing.T) {
	h := newHarness(t)
	seedClosedDoor(h)
	var p planResult
	h.ok("propose_reschedule_plan", proposeArgs("D-IN"), &p)
	args := func(key string) map[string]any { return map[string]any{"planId": *p.PlanID, "idempotencyKey": key} }

	// Expired: refused, and because the class is RETRYABLE the key is released, not stored.
	h.clock.now = t0.Add(usecases.PlanTTL)
	if msg := h.fail("apply_reschedule_plan", args("k-1")); !strings.HasPrefix(msg, "plan-expired:") {
		t.Fatalf("expired: %s", msg)
	}
	h.clock.now = t0
	var ok applyResult
	h.ok("apply_reschedule_plan", args("k-1"), &ok)
	if ok.Replayed || ok.Plan.Status != "APPLIED" {
		t.Fatalf("the key of a RETRYABLE refusal must be free again: %+v", ok)
	}
	// Applied once: a new key is refused, FINAL, and the refusal replays under its own key.
	if msg := h.fail("apply_reschedule_plan", args("k-2")); !strings.HasPrefix(msg, "plan-already-applied:") {
		t.Fatalf("second apply: %s", msg)
	}
	if msg := h.fail("apply_reschedule_plan", args("k-2")); !strings.HasPrefix(msg, "plan-already-applied:") {
		t.Fatalf("stored refusal: %s", msg)
	}
	var replay applyResult
	h.ok("apply_reschedule_plan", map[string]any{"planId": *p.PlanID, "idempotencyKey": "k-1", "agentId": "x"}, &replay)
	if !replay.Replayed {
		t.Fatalf("the winning key replays its stored answer: %+v", replay)
	}
	if msg := h.fail("apply_reschedule_plan", map[string]any{"planId": planN(99), "idempotencyKey": "k-3"}); !strings.HasPrefix(msg, "plan-not-found:") {
		t.Fatalf("unknown plan: %s", msg)
	}
	if msg := h.fail("apply_reschedule_plan", map[string]any{"planId": "nope", "idempotencyKey": "k-4"}); !strings.HasPrefix(msg, "invalid-plan-id:") {
		t.Fatalf("malformed id: %s", msg)
	}
	if msg := h.fail("apply_reschedule_plan", map[string]any{"planId": *p.PlanID, "idempotencyKey": ""}); !strings.HasPrefix(msg, "idempotency-key-required:") {
		t.Fatalf("no key: %s", msg)
	}
}

func wantFirstRow(t *testing.T, p planResult, id string) {
	t.Helper()
	r := p.Rows[0]
	if r.To == nil || r.Reason != nil {
		t.Fatalf("row = %+v", r)
	}
	if got := fmt.Sprintf("%s %s %s -> %s %s", r.AppointmentID, r.Action, r.From.DoorCode, r.To.DoorCode, r.Status); got != id+" RESCHEDULE D-IN -> D-BOTH PENDING" {
		t.Fatalf("row = %q", got)
	}
	if p.Trigger == nil || p.Trigger.DoorCode != "D-IN" || p.Trigger.ClosureID != nil || p.Summary.Rows != 1 || p.Summary.Reschedule != 1 {
		t.Fatalf("plan = %+v", p)
	}
}

func (h *harness) policyOn(grace, after int) {
	h.t.Helper()
	if _, err := h.svc.DeclareCalendarSettings(context.Background(), "WH1", views.SettingsView{
		MaxWindowMinutes: 240, SlotGranularityMinutes: 15, ArrivalToleranceMinutes: 15, NoShowGraceMinutes: 60, LateArrivalGraceMinutes: grace, NoShowAfterMinutes: after,
	}); err != nil {
		h.t.Fatal(err)
	}
}

func TestProposeLateArrivalActionsIsOffUntilTheSiteOptsIn(t *testing.T) {
	h := newHarness(t)
	seedClosedDoor(h)
	h.clock.now = at12
	var p planResult
	h.ok("propose_late_arrival_actions", map[string]any{"siteId": "WH1"}, &p)
	if p.Status != "NO_ACTION" || p.PlanID != nil || p.Kind != "LATE_ARRIVAL" || p.Note == nil || !strings.Contains(*p.Note, "OFF") {
		t.Fatalf("plan = %+v", p)
	}
	var cal struct {
		Settings struct{ LateArrivalGraceMinutes, NoShowAfterMinutes int } `json:"settings"`
	}
	h.ok("get_dock_calendar", map[string]any{"siteId": "WH1"}, &cal)
	if cal.Settings.LateArrivalGraceMinutes != 0 || cal.Settings.NoShowAfterMinutes != 0 {
		t.Fatalf("the policy must read OFF: %+v", cal.Settings)
	}
}

func TestLateArrivalPlanProposesInsideTheGraceAndChangesNothing(t *testing.T) {
	h := newHarness(t)
	h.policyOn(30, 0)
	id := seedClosedDoor(h) // INBOUND on D-IN, 08:00-10:00
	h.clock.now = at8.Add(20 * time.Minute)
	var p planResult
	h.ok("propose_late_arrival_actions", map[string]any{"siteId": "WH1"}, &p)
	if p.PlanID == nil || p.Kind != "LATE_ARRIVAL" || p.Status != "PROPOSED" || p.Trigger != nil || len(p.Rows) != 1 || p.Rows[0].Action != "RESCHEDULE" || p.Summary.Reschedule != 1 {
		t.Fatalf("in grace: %+v", p)
	}
	if got := len(h.svc.initiators); got != 0 {
		t.Fatalf("a proposal is no write: %d", got)
	}
	var got apptOut
	h.ok("get_appointment", map[string]any{"appointmentId": id}, &got)
	if got.State != "BOOKED" || got.Version != 1 {
		t.Fatalf("a proposal moved the appointment: %+v", got)
	}
}

func TestLateArrivalPlanThenApplyMarksTheNoShowAndAttributesIt(t *testing.T) {
	h := newHarness(t)
	h.policyOn(30, 0)
	id := seedClosedDoor(h)
	h.clock.now = at9 // the grace is over
	var q planResult
	h.ok("propose_late_arrival_actions", map[string]any{"siteId": "WH1"}, &q)
	if q.PlanID == nil || len(q.Rows) != 1 || q.Rows[0].Action != "MARK_NO_SHOW" || q.Rows[0].To != nil || q.Summary.NoShow != 1 {
		t.Fatalf("past the grace: %+v", q)
	}
	var r applyResult
	h.ok("apply_reschedule_plan", map[string]any{"planId": *q.PlanID, "idempotencyKey": "late-1", "approvedBy": "lead-7", "agentId": "ops-agent"}, &r)
	by := r.InitiatedBy
	if got := strings.Join([]string{r.Plan.Status, by.ProposalID, by.ApprovedBy}, "|"); got != "APPLIED|"+*q.PlanID+"|lead-7" || r.Plan.Summary.Applied != 1 {
		t.Fatalf("apply = %+v", r)
	}
	var got apptOut
	h.ok("get_appointment", map[string]any{"appointmentId": id}, &got)
	if got.State != "NO_SHOW" {
		t.Fatalf("appointment = %+v", got)
	}
	if names := h.eventNames(); names[len(names)-1] != "DockAppointmentNoShow" {
		t.Fatalf("events = %v", names)
	}
}

func TestProposeLateArrivalActionsRefusesWhatItCannotAnswer(t *testing.T) {
	h := newHarness(t)
	if msg := h.fail("propose_late_arrival_actions", map[string]any{"siteId": ""}); !strings.HasPrefix(msg, "invalid-argument:") {
		t.Errorf("no site: %s", msg)
	}
	if msg := h.fail("propose_late_arrival_actions", map[string]any{"siteId": "WH1", "horizonHours": 500}); !strings.HasPrefix(msg, "invalid-plan-request:") {
		t.Errorf("horizon: %s", msg)
	}
}
