package telemetry

import (
	"context"
	"testing"

	"go.opentelemetry.io/otel"
	sdkmetric "go.opentelemetry.io/otel/sdk/metric"
	"go.opentelemetry.io/otel/sdk/metric/metricdata"

	"github.com/claudioed/dock-scheduling/internal/application/usecases"
)

func TestAppointmentCommandCounterCarriesOutcomeAndReason(t *testing.T) {
	prev := otel.GetMeterProvider()
	reader := sdkmetric.NewManualReader()
	otel.SetMeterProvider(sdkmetric.NewMeterProvider(sdkmetric.WithReader(reader)))
	t.Cleanup(func() { otel.SetMeterProvider(prev) })
	m, err := New()
	if err != nil {
		t.Fatal(err)
	}
	m.AppointmentCommand(context.Background(), usecases.ActionBooked, usecases.OutcomeRejected, "door_double_booked")

	var got metricdata.ResourceMetrics
	if err := reader.Collect(context.Background(), &got); err != nil {
		t.Fatal(err)
	}
	for _, scope := range got.ScopeMetrics {
		for _, mm := range scope.Metrics {
			if mm.Name != "dock_scheduling.appointment.booked" {
				continue
			}
			sum, ok := mm.Data.(metricdata.Sum[int64])
			if !ok || len(sum.DataPoints) != 1 || sum.DataPoints[0].Value != 1 {
				t.Fatalf("data = %+v", mm.Data)
			}
			if v, _ := sum.DataPoints[0].Attributes.Value("reason"); v.AsString() != "door_double_booked" {
				t.Errorf("reason = %q", v.AsString())
			}
			return
		}
	}
	t.Fatal("counter dock_scheduling.appointment.booked was not recorded")
}
