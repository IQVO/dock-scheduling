package telemetry

import (
	"context"

	"go.opentelemetry.io/otel"
	"go.opentelemetry.io/otel/attribute"
	"go.opentelemetry.io/otel/metric"

	"github.com/claudioed/dock-scheduling/internal/application/usecases"
)

// meterName scopes this service's own instruments.
const meterName = "github.com/claudioed/dock-scheduling"

// commandCounters builds one OTel counter per appointment command,
// dock_scheduling.appointment.<action>. The global meter delegates to the
// provider Setup installs, so the call order does not matter.
func commandCounters() (map[string]metric.Int64Counter, error) {
	meter := otel.Meter(meterName)
	out := map[string]metric.Int64Counter{}
	for _, action := range []string{usecases.ActionBooked, usecases.ActionRescheduled, usecases.ActionCancelled} {
		c, err := meter.Int64Counter("dock_scheduling.appointment."+action,
			metric.WithDescription("Appointment commands ("+action+") by outcome and reason."),
			metric.WithUnit("{command}"))
		if err != nil {
			return nil, err
		}
		out[action] = c
	}
	return out, nil
}

// AppointmentCommand implements ports.Metrics.
func (m *Metrics) AppointmentCommand(ctx context.Context, action, outcome, reason string) {
	if c, ok := m.commands[action]; ok {
		c.Add(ctx, 1, metric.WithAttributes(attribute.String("outcome", outcome), attribute.String("reason", reason)))
	}
}
