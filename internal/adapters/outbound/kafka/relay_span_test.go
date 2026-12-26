package kafka_test

import (
	"context"
	"errors"
	"testing"

	"go.opentelemetry.io/otel"
	"go.opentelemetry.io/otel/codes"
	"go.opentelemetry.io/otel/propagation"
	sdktrace "go.opentelemetry.io/otel/sdk/trace"
	"go.opentelemetry.io/otel/sdk/trace/tracetest"
	"go.opentelemetry.io/otel/trace"

	"github.com/claudioed/dock-scheduling/internal/adapters/outbound/kafka"
)

func recordSpans(t *testing.T) *tracetest.SpanRecorder {
	t.Helper()
	prevTP, prevProp := otel.GetTracerProvider(), otel.GetTextMapPropagator()
	rec := tracetest.NewSpanRecorder()
	otel.SetTracerProvider(sdktrace.NewTracerProvider(sdktrace.WithSpanProcessor(rec)))
	otel.SetTextMapPropagator(propagation.TraceContext{})
	t.Cleanup(func() {
		otel.SetTracerProvider(prevTP)
		otel.SetTextMapPropagator(prevProp)
	})
	return rec
}

// One producer span per published message, each continuing the trace stored
// with the outbox row and carried in the message headers.
func TestRelaySinkPublishesOneProducerSpanPerMessageInTheRowsTrace(t *testing.T) {
	rec := recordSpans(t)
	row := openedRow()
	row.Trace = map[string]string{"traceparent": "00-4bf92f3577b34da6a3ce929d0e0e4736-00f067aa0ba902b7-01"}
	w := &fakeWriter{}

	if err := kafka.NewRelaySinkWithWriter(w).Handle(context.Background(), row); err != nil {
		t.Fatal(err)
	}

	spans := rec.Ended()
	if len(spans) != 2 || len(w.last()) != 2 {
		t.Fatalf("spans = %d, messages = %d", len(spans), len(w.last()))
	}
	for i, span := range spans {
		if span.SpanKind() != trace.SpanKindProducer || span.Parent().SpanID().String() != "00f067aa0ba902b7" {
			t.Errorf("span %s: kind %v parent %s", span.Name(), span.SpanKind(), span.Parent().SpanID())
		}
		var got string
		for _, h := range w.last()[i].Headers {
			if h.Key == "traceparent" {
				got = string(h.Value)
			}
		}
		want := "00-4bf92f3577b34da6a3ce929d0e0e4736-" + span.SpanContext().SpanID().String() + "-01"
		if got != want {
			t.Errorf("message %d traceparent = %q, want %q", i, got, want)
		}
	}
}

func TestRelaySinkMarksTheProducerSpanOfAFailedWrite(t *testing.T) {
	rec := recordSpans(t)
	sink := kafka.NewRelaySinkWithWriter(&fakeWriter{err: errors.New("broker down")})

	if err := sink.Handle(context.Background(), openedRow()); err == nil {
		t.Fatal("want the write error")
	}
	for _, span := range rec.Ended() {
		if span.Status().Code != codes.Error {
			t.Errorf("span %s status = %v", span.Name(), span.Status())
		}
	}
	if len(rec.Ended()) == 0 {
		t.Fatal("no producer span")
	}
}
