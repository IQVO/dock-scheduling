//go:build integration

package postgres_test

import (
	"context"
	"testing"

	"go.opentelemetry.io/otel"
	"go.opentelemetry.io/otel/propagation"
	sdktrace "go.opentelemetry.io/otel/sdk/trace"
	"go.opentelemetry.io/otel/sdk/trace/tracetest"

	"github.com/claudioed/dock-scheduling/internal/adapters/outbound/postgres"
	"github.com/claudioed/dock-scheduling/internal/application/outbox"
	"github.com/claudioed/dock-scheduling/internal/testing/pgtest"
)

// The trace of the write is stored with the outbox row and handed to the relay;
// the pool built by NewPool traces its queries under the caller's span.
func TestOutboxRowCarriesTheWriteTraceAndThePoolIsTraced(t *testing.T) {
	prevTP, prevProp := otel.GetTracerProvider(), otel.GetTextMapPropagator()
	rec := tracetest.NewSpanRecorder()
	otel.SetTracerProvider(sdktrace.NewTracerProvider(sdktrace.WithSpanProcessor(rec)))
	otel.SetTextMapPropagator(propagation.TraceContext{})
	t.Cleanup(func() {
		otel.SetTracerProvider(prevTP)
		otel.SetTextMapPropagator(prevProp)
	})
	fixture := pgtest.NewPool(t)
	pool, err := postgres.NewPool(context.Background(), fixture.Config().ConnString())
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(pool.Close)

	ctx, span := otel.Tracer("test").Start(context.Background(), "write")
	_, events := booked(t, 1, "D1", 0)
	if err := postgres.NewOutboxPublisher(pool).PublishAppointmentEvents(ctx, events...); err != nil {
		t.Fatal(err)
	}
	span.End()
	want := span.SpanContext().TraceID().String()

	var got map[string]string
	if _, err := postgres.NewOutboxStore(pool).Drain(context.Background(), 10, 0, func(_ context.Context, row outbox.Row) error {
		got = row.Trace
		return nil
	}); err != nil {
		t.Fatal(err)
	}
	if tp := got["traceparent"]; len(tp) < 36 || tp[3:35] != want {
		t.Fatalf("row trace = %v, want trace %s", got, want)
	}
	traced := 0
	for _, s := range rec.Ended() {
		if s.Parent().SpanID() == span.SpanContext().SpanID() {
			traced++
		}
	}
	if traced == 0 {
		t.Error("no query span under the write span")
	}
}
