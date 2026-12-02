package mcp

import (
	"context"

	"github.com/modelcontextprotocol/go-sdk/mcp"

	"github.com/claudioed/dock-scheduling/internal/application/usecases"
	"github.com/claudioed/dock-scheduling/internal/domain/dockplan"
)

// The reschedule plan tools (ADR 0016): propose_reschedule_plan (L2) stores ONE
// plan for a door that loses its capacity and changes no appointment;
// propose_late_arrival_actions (L2) stores ONE plan for the late appointments of
// a site that opted into the late-arrival policy, also without changing any;
// apply_reschedule_plan (L3) executes a stored plan once, after a person
// approved it. The slot logic is the calendar's own availability and the same
// booking rules as reschedule_appointment, in deterministic code.

func (d Deps) registerPlanTools(server *mcp.Server) {
	destructive := true
	idempotent := true

	addTool(server, &mcp.Tool{
		Name: "propose_reschedule_plan",
		Description: "A door loses its capacity (closed for maintenance, an interlock tripped): propose how to move the BOOKED appointments on it. Give siteId and either doorCode with from and to (RFC 3339, at most 14 days) \u2014 call this BEFORE scheduling the closure, which is refused while appointments cover it \u2014 or the closureId of a scheduled closure. " +
			"Returns ONE stored plan with an id, an expiry (one hour) and status PROPOSED: per affected appointment the earliest valid slot of the same length on any door of the site that takes its direction, never before its own window start or now, found with the calendar's availability and the same booking rules (a door listed free here can still be refused at apply time if the slot was taken meanwhile); and, as UNPLACED rows, the appointments that cannot be placed with the reason (NO_SLOT_IN_HORIZON, NO_DOOR_FOR_DIRECTION, CARRIER_SUSPENDED, NOT_RESCHEDULABLE). " +
			"horizonHours (default 72, at most 336) bounds the search: a slot may start up to that many hours after the appointment's own earliest start. It changes NO appointment, door or calendar: show the plan to a person, and only a person's approval may lead to apply_reschedule_plan. When nothing is affected the answer is status NO_ACTION with no planId and nothing is stored.",
		Annotations: &mcp.ToolAnnotations{ReadOnlyHint: true},
		Meta:        authorityMeta(authorityL2),
	}, d.proposeReschedulePlan)

	addTool(server, &mcp.Tool{
		Name: "propose_late_arrival_actions",
		Description: "The late-arrival policy of a site (opt-in: the site sets lateArrivalGraceMinutes above 0 in its calendar settings; with 0, the default, the answer is status NO_ACTION and nothing is proposed). Give siteId. " +
			"For the BOOKED appointments of the site that have not arrived and whose window started it returns ONE stored plan (id, one hour expiry, status PROPOSED): inside the grace (lateArrivalGraceMinutes after the window start) the next valid slot, like propose_reschedule_plan (RESCHEDULE rows, or UNPLACED rows with the reason); from the no-show instant (noShowAfterMinutes after the window start, default right after the grace) a MARK_NO_SHOW row, which frees the capacity of the door. Between the two nothing is proposed yet. " +
			"horizonHours (default 72, at most 336) bounds the slot search. It changes NO appointment: nothing is moved and nothing is marked no-show unless a person approves the plan and apply_reschedule_plan runs it. Nothing late: status NO_ACTION, nothing stored.",
		Annotations: &mcp.ToolAnnotations{ReadOnlyHint: true},
		Meta:        authorityMeta(authorityL2),
	}, d.proposeLateArrivalActions)

	addTool(server, &mcp.Tool{
		Name: "apply_reschedule_plan",
		Description: "Apply a stored plan (propose_reschedule_plan or propose_late_arrival_actions returned it), once, after a person approved it. Runs the reschedule use case for every RESCHEDULE row in plan order, and the no-show use case for every MARK_NO_SHOW row (only while the site's late-arrival policy still says no-show for it), inside the idempotency guard, with the appointment version the proposal saw: " +
			"a row whose appointment changed since (another version, or no longer BOOKED) is SKIPPED with the reason, a row the calendar now refuses (slot taken, door closed, carrier suspended) is FAILED with the reason, the other rows still move. The plan is then APPLIED and can never be applied again (plan-already-applied); a plan past its expiry is refused (plan-expired) and a new one must be proposed. " +
			"Every DockAppointmentRescheduled and DockAppointmentNoShow it raises carries initiated_by with your proposalId (default: the plan id), approvedBy and agentId. Needs an idempotencyKey.",
		Annotations: &mcp.ToolAnnotations{ReadOnlyHint: false, DestructiveHint: &destructive, IdempotentHint: idempotent},
		Meta:        authorityMeta(authorityL3),
	}, d.applyReschedulePlan)
}

// --- propose_reschedule_plan ------------------------------------------------------

type proposePlanInput struct {
	SiteID       string `json:"siteId" jsonschema:"the site whose door loses capacity"`
	DoorCode     string `json:"doorCode,omitempty" jsonschema:"optional (with from and to): the door that is closed, a door of the site"`
	From         string `json:"from,omitempty" jsonschema:"optional (with doorCode and to): RFC 3339 start of the closed window"`
	To           string `json:"to,omitempty" jsonschema:"optional (with doorCode and from): RFC 3339 end of the closed window, at most 14 days after from"`
	ClosureID    string `json:"closureId,omitempty" jsonschema:"optional: the id (clo-<uuid>) of a scheduled closure of the site, instead of doorCode, from and to"`
	HorizonHours int    `json:"horizonHours,omitempty" jsonschema:"optional: a slot may start up to this many hours after the appointment's own earliest start, 1..336 (default 72)"`
}

func (d Deps) proposeReschedulePlan(ctx context.Context, in proposePlanInput) (planOut, error) {
	if err := requireText("siteId", in.SiteID); err != nil {
		return planOut{}, err
	}
	from, err := parseTime("from", in.From)
	if err != nil {
		return planOut{}, err
	}
	to, err := parseTime("to", in.To)
	if err != nil {
		return planOut{}, err
	}
	v, err := d.Service.ProposeReschedulePlan(ctx, usecases.ProposePlanCommand{SiteID: in.SiteID, DoorCode: in.DoorCode, From: from, To: to, ClosureID: in.ClosureID, HorizonHours: in.HorizonHours})
	if err != nil {
		return planOut{}, err
	}
	return toPlan(v), nil
}

// --- propose_late_arrival_actions -------------------------------------------------

type proposeLateInput struct {
	SiteID       string `json:"siteId" jsonschema:"the site whose late appointments to look at"`
	HorizonHours int    `json:"horizonHours,omitempty" jsonschema:"optional: a slot may start up to this many hours after now, 1..336 (default 72)"`
}

func (d Deps) proposeLateArrivalActions(ctx context.Context, in proposeLateInput) (planOut, error) {
	if err := requireText("siteId", in.SiteID); err != nil {
		return planOut{}, err
	}
	v, err := d.Service.ProposeLateArrivalActions(ctx, usecases.LateArrivalCommand{SiteID: in.SiteID, HorizonHours: in.HorizonHours})
	if err != nil {
		return planOut{}, err
	}
	return toPlan(v), nil
}

// --- apply_reschedule_plan --------------------------------------------------------

type applyPlanInput struct {
	PlanID string `json:"planId" jsonschema:"the plan id (plan-<uuid>) a person approved"`
	attribution
}

// applyPlanOut is the answer of apply_reschedule_plan: the plan with the
// outcome of every row, the attribution and whether it is a replay.
type applyPlanOut struct {
	Plan        planOut        `json:"plan"`
	InitiatedBy initiatedByOut `json:"initiatedBy"`
	Replayed    bool           `json:"replayed"`
}

func (o *applyPlanOut) attribute(by initiatedByOut) { o.InitiatedBy = by }
func (o *applyPlanOut) markReplayed(r bool)         { o.Replayed = r }
func (o *applyPlanOut) logFields() []any {
	return []any{"plan_id", o.Plan.PlanID, "applied", o.Plan.Summary.Applied, "failed", o.Plan.Summary.Failed, "skipped", o.Plan.Summary.Skipped}
}

func (d Deps) applyReschedulePlan(ctx context.Context, in applyPlanInput) (applyPlanOut, error) {
	if err := dockplan.CheckID(in.PlanID); err != nil {
		return applyPlanOut{}, err
	}
	att := in.attribution
	if att.ProposalID == "" {
		att.ProposalID = in.PlanID // the events then say which plan moved them
	}
	return writeTool[applyPlanOut](ctx, d, "apply_reschedule_plan", att, map[string]string{"planId": in.PlanID}, func(ctx context.Context) (applyPlanOut, error) {
		v, err := d.Service.ApplyReschedulePlan(ctx, in.PlanID)
		return applyPlanOut{Plan: toPlan(v)}, err
	})
}
