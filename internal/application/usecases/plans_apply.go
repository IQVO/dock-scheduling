package usecases

import (
	"context"
	"errors"
	"fmt"

	"github.com/claudioed/dock-scheduling/internal/application/ports"
	"github.com/claudioed/dock-scheduling/internal/application/views"
	"github.com/claudioed/dock-scheduling/internal/domain/carrier"
	"github.com/claudioed/dock-scheduling/internal/domain/dockappointment"
	"github.com/claudioed/dock-scheduling/internal/domain/dockcalendar"
	"github.com/claudioed/dock-scheduling/internal/domain/dockplan"
	"github.com/claudioed/dock-scheduling/internal/domain/shared"
)

// ApplyReschedulePlan applies a stored plan ONCE, after a person approved it.
// It runs in the unit of work the caller's idempotency guard opened, so the
// plan row, every appointment it moves and their outbox facts commit
// together. The plan is refused when it was already applied or has expired.
// Each RESCHEDULE row runs the existing RescheduleAppointment use case with the
// version the proposal saw: an appointment that is at another version, or no
// longer BOOKED, is SKIPPED (the plan is stale for that row), a refusal of the
// use case (the slot was taken, the door closed, the carrier suspended since)
// is recorded as FAILED, and neither stops the other rows. Anything that is
// not a business refusal aborts the whole apply and rolls it back. The
// initiated_by of the context is stamped on every fact, as for any agent write.
func (s *Service) ApplyReschedulePlan(ctx context.Context, planID string) (views.PlanView, error) {
	var out views.PlanView
	err := s.d.UoW.Do(ctx, func(ctx context.Context) error {
		if err := dockplan.CheckID(planID); err != nil {
			return err
		}
		plan, err := s.d.Plans.GetForUpdate(ctx, planID)
		if err != nil {
			return err
		}
		now := s.d.Clock.Now()
		if err := plan.CheckApplicable(now); err != nil {
			return err
		}
		loaded := plan.Version()
		if err := s.applyRows(ctx, plan); err != nil {
			return err
		}
		if err := plan.Complete(now); err != nil {
			return err
		}
		if err := s.d.Plans.Update(ctx, plan, loaded); err != nil {
			return err
		}
		out = toPlanView(plan, now)
		return nil
	})
	return out, err
}

// applyRows runs every pending row in plan order and records how each ended.
func (s *Service) applyRows(ctx context.Context, plan *dockplan.Plan) error {
	for _, row := range plan.Rows() {
		if row.Status != dockplan.RowPending {
			continue
		}
		status, outcome, err := s.applyRow(ctx, row)
		if err != nil {
			return err
		}
		if err := plan.Resolve(row.Position, status, outcome); err != nil {
			return err
		}
	}
	return nil
}

// applyRow executes one actionable row and says how it ended.
func (s *Service) applyRow(ctx context.Context, row dockplan.Row) (dockplan.RowStatus, string, error) {
	a, err := s.d.Appointments.GetForUpdate(ctx, row.AppointmentID)
	if errors.Is(err, ports.ErrNotFound) {
		return dockplan.RowSkipped, "the appointment no longer exists", nil
	}
	if err != nil {
		return "", "", err
	}
	if a.Version() != row.ExpectedVersion || a.State() != dockappointment.Booked {
		return dockplan.RowSkipped, fmt.Sprintf("the appointment changed since the proposal: it was BOOKED at version %d, it is %s at version %d", row.ExpectedVersion, a.State(), a.Version()), nil
	}
	if row.Action == dockplan.MarkNoShow {
		return s.applyNoShow(ctx, a)
	}
	_, err = s.RescheduleAppointment(ctx, RescheduleCommand{
		AppointmentID: row.AppointmentID, DoorCode: row.ToDoor.String(), WindowStart: row.ToStart, WindowEnd: row.ToEnd, ExpectedVersion: row.ExpectedVersion,
	})
	switch {
	case err == nil:
		return dockplan.RowApplied, "", nil
	case isRefusal(err):
		return dockplan.RowFailed, err.Error(), nil
	}
	return "", "", err
}

// refusals are the business refusals a row's use case can answer: the apply
// records them on the row and goes on, whatever else it meets aborts.
var refusals = []error{
	dockappointment.ErrWindowInPast, dockappointment.ErrInvalidWindow, dockappointment.ErrUnknownDoor, dockappointment.ErrDoorFlowMismatch,
	dockappointment.ErrDoorDoubleBooked, dockappointment.ErrIllegalTransition, dockappointment.ErrConcurrentUpdate, dockappointment.ErrNoShowTooEarly,
	dockcalendar.ErrDoorUnavailable, carrier.ErrCarrierSuspended, ErrPreconditionFailed, shared.ErrInvalidDoorCode,
}

func isRefusal(err error) bool {
	for _, r := range refusals {
		if errors.Is(err, r) {
			return true
		}
	}
	return false
}

// applyNoShow marks one appointment NO_SHOW under the late-arrival policy
// as it stands NOW: only when the policy still says no-show for it (a site
// that turned the policy off, or an appointment whose window moved, ends in a
// FAILED row). The appointment's own no-show rule (window end + the site's
// grace) is replaced for this one call by the policy's instant, which is the
// whole point of the policy: the capacity is freed before the sweep would.
func (s *Service) applyNoShow(ctx context.Context, a *dockappointment.DockAppointment) (dockplan.RowStatus, string, error) {
	cal, err := s.d.Calendars.Get(ctx, a.SiteID())
	if err != nil {
		return "", "", err
	}
	policy := policyOf(cal.Settings())
	now := s.d.Clock.Now()
	w := a.Window()
	if verdict := policy.Classify(w.Start(), now); verdict != dockplan.NoShow {
		return dockplan.RowFailed, fmt.Sprintf("the late-arrival policy of the site no longer proposes a no-show for it: it says %s", verdict), nil
	}
	rules := rulesOf(cal.Settings())
	rules.NoShowGrace = policy.NoShowAt(w.Start()).Sub(w.End())
	loaded := a.Version()
	events, err := a.MarkNoShow(rules, now)
	switch {
	case err == nil:
		return dockplan.RowApplied, "", s.saveAndPublish(ctx, a, loaded, events)
	case isRefusal(err):
		return dockplan.RowFailed, err.Error(), nil
	}
	return "", "", err
}
