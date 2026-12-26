package usecases

import (
	"context"
	"errors"

	"github.com/claudioed/dock-scheduling/internal/domain/dockappointment"
)

// The actions and outcomes of the appointment command counters.
const (
	ActionBooked      = "booked"
	ActionRescheduled = "rescheduled"
	ActionCancelled   = "cancelled"

	OutcomeAccepted = "accepted"
	OutcomeRejected = "rejected"
	OutcomeError    = "error"
)

// countedRefusals are the business refusals the counters name; the list is closed so
// the reason label stays bounded.
var countedRefusals = []struct {
	err    error
	reason string
}{
	{dockappointment.ErrDoorDoubleBooked, "door_double_booked"},
	{dockappointment.ErrAsnAlreadyScheduled, "asn_already_scheduled"},
	{dockappointment.ErrUnknownDoor, "unknown_door"},
	{dockappointment.ErrInvalidWindow, "invalid_window"},
	{dockappointment.ErrIllegalTransition, "illegal_transition"},
}

// countCommand records how one appointment command ended. The reason of an
// accepted command is "none"; a failure outside the list is error/other (it
// may be a refusal or an infrastructure fault; the trace tells which).
func (s *Service) countCommand(ctx context.Context, action string, err error) {
	if s.d.Metrics == nil {
		return
	}
	outcome, reason := classify(err)
	s.d.Metrics.AppointmentCommand(ctx, action, outcome, reason)
}

func classify(err error) (outcome, reason string) {
	if err == nil {
		return OutcomeAccepted, "none"
	}
	for _, r := range countedRefusals {
		if errors.Is(err, r.err) {
			return OutcomeRejected, r.reason
		}
	}
	if isRefusal(err) {
		return OutcomeRejected, "other"
	}
	return OutcomeError, "other"
}
