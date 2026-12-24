package mcp

import (
	"context"
	"time"

	"github.com/claudioed/dock-scheduling/internal/application/repository"
	"github.com/claudioed/dock-scheduling/internal/application/usecases"
	"github.com/claudioed/dock-scheduling/internal/application/views"
	"github.com/claudioed/dock-scheduling/internal/domain/carrier"
)

// Service is the slice of the application's use cases the tools drive:
// *usecases.Service satisfies it, and so does a test double. Every method is
// one the REST adapter calls too, with the same meaning.
type Service interface {
	GetAppointment(ctx context.Context, id string) (views.AppointmentView, error)
	ListAppointments(ctx context.Context, f repository.AppointmentFilter, limit int, cursor string) (views.AppointmentPage, error)
	ListAtRisk(ctx context.Context, siteID string, limit int, cursor string) (views.AppointmentPage, error)
	GetDoorAvailability(ctx context.Context, doorCode string, from, to time.Time, minutes int) (views.DoorAvailabilityView, error)
	GetDockCalendar(ctx context.Context, siteID string) (views.DockCalendarView, error)

	BookAppointment(ctx context.Context, cmd usecases.BookCommand) (views.AppointmentView, error)
	RescheduleAppointment(ctx context.Context, cmd usecases.RescheduleCommand) (views.AppointmentView, error)
	CancelAppointment(ctx context.Context, cmd usecases.CancelCommand) (views.AppointmentView, error)
	ReportEta(ctx context.Context, cmd usecases.EtaCommand) (views.EtaResult, error)

	// The reschedule plan (ADR 0016): propose stores a plan and changes no
	// appointment; apply moves the appointments of a stored plan once.
	ProposeReschedulePlan(ctx context.Context, cmd usecases.ProposePlanCommand) (views.PlanView, error)
	GetDockBriefing(ctx context.Context, q usecases.BriefingQuery) (views.BriefingView, error)
	ProposeLateArrivalActions(ctx context.Context, cmd usecases.LateArrivalCommand) (views.PlanView, error)
	ApplyReschedulePlan(ctx context.Context, planID string) (views.PlanView, error)

	// The carrier registry (ADR 0012).
	GetCarrier(ctx context.Context, scac string) (views.CarrierView, error)
	ListCarriers(ctx context.Context, status carrier.Status, limit int, cursor string) (views.CarrierPage, error)
	RegisterCarrier(ctx context.Context, cmd usecases.RegisterCarrierCommand) (views.CarrierResult, error)
	SuspendCarrier(ctx context.Context, cmd usecases.SuspendCarrierCommand) (views.CarrierView, error)
	ReinstateCarrier(ctx context.Context, cmd usecases.ReinstateCarrierCommand) (views.CarrierView, error)
}

// Idempotent runs a write at most once per idempotency key: *usecases.Idempotency
// satisfies it.
type Idempotent interface {
	Do(ctx context.Context, key, fingerprint string, work func(ctx context.Context) ([]byte, error), classify usecases.Failure) (usecases.Outcome, error)
}

// Deps is everything the MCP tools need, injected by the composition root. The
// adapter never constructs an outbound adapter itself.
type Deps struct {
	Service     Service
	Idempotency Idempotent
}

var _ Service = (*usecases.Service)(nil)
var _ Idempotent = usecases.Idempotency{}
