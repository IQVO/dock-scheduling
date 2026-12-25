package telemetry

import (
	"context"
	"log/slog"
	"testing"

	"go.opentelemetry.io/otel"
	sdktrace "go.opentelemetry.io/otel/sdk/trace"
)

func TestServiceNameFallsBack(t *testing.T) {
	if got := ServiceName("dock-scheduling", func(string) string { return "" }); got != "dock-scheduling" {
		t.Errorf("fallback = %q", got)
	}
	if got := ServiceName("dock-scheduling", func(string) string { return "override" }); got != "override" {
		t.Errorf("override = %q", got)
	}
}

func TestStartInstallsProvidersAndPropagatorWithoutACollector(t *testing.T) {
	prevTP, prevMP, prevProp := otel.GetTracerProvider(), otel.GetMeterProvider(), otel.GetTextMapPropagator()
	t.Cleanup(func() {
		otel.SetTracerProvider(prevTP)
		otel.SetMeterProvider(prevMP)
		otel.SetTextMapPropagator(prevProp)
	})
	env := map[string]string{"OTEL_EXPORTER_OTLP_ENDPOINT": "127.0.0.1:1"}
	stop := Start(context.Background(), "dock-scheduling", func(k string) string { return env[k] }, slog.Default())
	defer stop()
	if _, ok := otel.GetTracerProvider().(*sdktrace.TracerProvider); !ok {
		t.Errorf("tracer provider = %T", otel.GetTracerProvider())
	}
	if len(otel.GetTextMapPropagator().Fields()) == 0 {
		t.Error("no propagator installed")
	}
}
