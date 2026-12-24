package features_test

import (
	"errors"
	"fmt"
	"strings"
	"time"

	"github.com/cucumber/godog"

	"github.com/claudioed/dock-scheduling/internal/application/usecases"
	"github.com/claudioed/dock-scheduling/internal/domain/dockplan"
)

// registerPlanSteps registers the reschedule plan steps (ADR 0016). The plan
// tools are MCP-only, so the steps call the same use cases with the initiator
// the MCP adapter puts in the context.
func registerPlanSteps(sc *godog.ScenarioContext, w *world) {
	sc.Step(`^door (\S+) closes from (\d\d:\d\d) to (\d\d:\d\d) and a reschedule plan is proposed$`, func(door, from, to string) error {
		return w.proposePlan(door, from, to, 0)
	})
	sc.Step(`^door (\S+) closes from (\d\d:\d\d) to (\d\d:\d\d) and a reschedule plan with a (\d+) hour horizon is proposed$`, w.proposePlan2)
	sc.Step(`^site (\S+) opts into the late-arrival policy with a grace of (\d+) minutes and no-show after (\d+) minutes$`, w.optIntoLatePolicy)
	sc.Step(`^site (\S+) turns the late-arrival policy off$`, func(site string) error { return w.optIntoLatePolicy(site, 0, 0) })
	sc.Step(`^a late-arrival plan is proposed for site (\S+)$`, func(site string) error {
		w.plan, w.planErr = w.svc.ProposeLateArrivalActions(w.ctx, usecases.LateArrivalCommand{SiteID: site})
		return nil
	})
	sc.Step(`^the plan marks appointment "([^"]+)" no-show$`, w.wantPlanNoShow)
	sc.Step(`^agent "([^"]*)" applies the plan approved by "([^"]*)"$`, w.applyPlan)
	sc.Step(`^the plan is (PROPOSED|APPLIED) with (\d+) rows and expires at (\d\d:\d\d)$`, w.wantPlanProposed)
	sc.Step(`^the plan is APPLIED with (\d+) rows applied$`, w.wantPlanApplied)
	sc.Step(`^the plan has no action$`, func() error {
		if w.planErr != nil || w.plan.Status != "NO_ACTION" || w.plan.PlanID != "" {
			return fmt.Errorf("plan = %+v, err = %v, want NO_ACTION", w.plan, w.planErr)
		}
		return nil
	})
	sc.Step(`^the plan moves appointment "([^"]+)" to door (\S+) from (\d\d:\d\d) to (\d\d:\d\d)$`, w.wantPlanMove)
	sc.Step(`^the plan cannot place appointment "([^"]+)" because of (\S+)$`, w.wantPlanRefusal)
	sc.Step(`^plan row of appointment "([^"]+)" is (APPLIED|FAILED|SKIPPED)$`, w.wantRowStatus)
	sc.Step(`^the plan call is refused with (\S+)$`, w.wantPlanRefusedWith)
	sc.Step(`^every (DockAppointmentRescheduled|DockAppointmentNoShow) carries initiated_by via mcp for the plan, approved by "([^"]*)" and agent "([^"]*)"$`, w.wantInitiatedBy)
	sc.Step(`^no DockAppointmentBooked carries initiated_by$`, func() error {
		for _, f := range w.store.PublishedWire() {
			if f.Event == "DockAppointmentBooked" && strings.Contains(string(f.Data), "initiated_by") {
				return fmt.Errorf("a REST booking carries initiated_by: %s", f.Data)
			}
		}
		return nil
	})
}

func (w *world) proposePlan2(door, from, to string, hours int) error {
	return w.proposePlan(door, from, to, hours)
}

func (w *world) proposePlan(door, from, to string, hours int) error {
	f, err := atTime(from)
	if err != nil {
		return err
	}
	t, err := atTime(to)
	if err != nil {
		return err
	}
	w.plan, w.planErr = w.svc.ProposeReschedulePlan(w.ctx, usecases.ProposePlanCommand{SiteID: "WH1", DoorCode: door, From: f, To: t, HorizonHours: hours})
	return nil
}

func (w *world) applyPlan(agent, approver string) error {
	by, err := usecases.NewInitiator(usecases.ViaMCP, w.plan.PlanID, approver, agent)
	if err != nil {
		return err
	}
	planID := w.plan.PlanID
	applied, err := w.svc.ApplyReschedulePlan(usecases.WithInitiator(w.ctx, by), planID)
	w.planErr = err
	if err == nil {
		w.plan = applied
	}
	return nil
}

func (w *world) wantPlanProposed(status string, rows int, expires string) error {
	if w.planErr != nil {
		return w.planErr
	}
	want, err := atTime(expires)
	if err != nil {
		return err
	}
	if w.plan.Status != status || len(w.plan.Rows) != rows || !w.plan.ExpiresAt.Equal(want) || w.plan.PlanID == "" {
		return fmt.Errorf("plan = %s with %d rows expiring %s, want %s with %d rows expiring %s", w.plan.Status, len(w.plan.Rows), w.plan.ExpiresAt.Format(time.RFC3339), status, rows, want.Format(time.RFC3339))
	}
	return nil
}

func (w *world) wantPlanApplied(applied int) error {
	if w.planErr != nil {
		return w.planErr
	}
	if w.plan.Status != "APPLIED" || w.plan.Summary.Applied != applied {
		return fmt.Errorf("plan = %s with %d rows applied, want APPLIED with %d (%+v)", w.plan.Status, w.plan.Summary.Applied, applied, w.plan.Summary)
	}
	return nil
}

func (w *world) planRow(alias string) (int, error) {
	id, ok := w.appointments[alias]
	if !ok {
		return 0, fmt.Errorf("no appointment %q", alias)
	}
	for i, r := range w.plan.Rows {
		if r.AppointmentID == id {
			return i, nil
		}
	}
	return 0, fmt.Errorf("the plan has no row for %q: %+v", alias, w.plan.Rows)
}

func (w *world) wantPlanMove(alias, door, from, to string) error {
	i, err := w.planRow(alias)
	if err != nil {
		return err
	}
	r := w.plan.Rows[i]
	start, _ := atTime(from)
	end, _ := atTime(to)
	if r.Action != "RESCHEDULE" || r.ToDoorCode != door || r.ToWindowStart == nil || !r.ToWindowStart.Equal(start) || !r.ToWindowEnd.Equal(end) {
		return fmt.Errorf("row of %q = %+v, want a move to %s %s-%s", alias, r, door, from, to)
	}
	return nil
}

func (w *world) wantPlanRefusal(alias, reason string) error {
	i, err := w.planRow(alias)
	if err != nil {
		return err
	}
	if r := w.plan.Rows[i]; r.Action != "UNPLACED" || r.Reason != reason {
		return fmt.Errorf("row of %q = %+v, want UNPLACED because of %s", alias, r, reason)
	}
	return nil
}

func (w *world) wantRowStatus(alias, status string) error {
	i, err := w.planRow(alias)
	if err != nil {
		return err
	}
	if r := w.plan.Rows[i]; r.Status != status {
		return fmt.Errorf("row of %q is %s (%s), want %s", alias, r.Status, r.Outcome, status)
	}
	return nil
}

func (w *world) wantPlanRefusedWith(kind string) error {
	want := map[string]error{"plan-already-applied": dockplan.ErrPlanAlreadyApplied, "plan-expired": dockplan.ErrPlanExpired}[kind]
	if want == nil {
		return fmt.Errorf("unknown refusal %q", kind)
	}
	if !errors.Is(w.planErr, want) {
		return fmt.Errorf("plan call error = %v, want %v", w.planErr, want)
	}
	return nil
}

func (w *world) wantInitiatedBy(event, approver, agent string) error {
	n := 0
	for _, f := range w.store.PublishedWire() {
		if f.Event != event {
			continue
		}
		n++
		want := fmt.Sprintf(`"initiated_by":{"via":"mcp","proposal_id":"%s","approved_by":"%s","agent_id":"%s"}`, w.plan.PlanID, approver, agent)
		if !strings.Contains(string(f.Data), want) {
			return fmt.Errorf("fact %s does not carry %s", f.Data, want)
		}
	}
	if n == 0 {
		return fmt.Errorf("no %s was published", event)
	}
	return nil
}

// optIntoLatePolicy declares the settings of a site through REST, the way a planner does.
func (w *world) optIntoLatePolicy(site string, grace, after int) error {
	return w.call("PUT", "/sites/"+site+"/dock-calendar/settings", map[string]int{
		"maxWindowMinutes": 240, "slotGranularityMinutes": 15, "arrivalToleranceMinutes": 15, "noShowGraceMinutes": 60,
		"lateArrivalGraceMinutes": grace, "noShowAfterMinutes": after,
	})
}

func (w *world) wantPlanNoShow(alias string) error {
	i, err := w.planRow(alias)
	if err != nil {
		return err
	}
	if r := w.plan.Rows[i]; r.Action != "MARK_NO_SHOW" || r.ToDoorCode != "" || r.ToWindowStart != nil {
		return fmt.Errorf("row of %q = %+v, want a no-show proposal", alias, r)
	}
	return nil
}
