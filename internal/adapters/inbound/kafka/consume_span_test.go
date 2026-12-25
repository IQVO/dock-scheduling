package kafka

import (
	"context"
	"errors"
	"testing"

	ce "github.com/cloudevents/sdk-go/v2/event"
	kafkago "github.com/segmentio/kafka-go"
	"go.opentelemetry.io/otel"
	"go.opentelemetry.io/otel/codes"
	"go.opentelemetry.io/otel/propagation"
	sdktrace "go.opentelemetry.io/otel/sdk/trace"
	"go.opentelemetry.io/otel/sdk/trace/tracetest"
	"go.opentelemetry.io/otel/trace"
)

// Every consumed message gets a consumer span parented on the producer in its
// headers; the handler runs inside it and a failure is recorded on it.
func TestConsumerRunsEachMessageInAConsumerSpan(t *testing.T) {
	prevTP, prevProp := otel.GetTracerProvider(), otel.GetTextMapPropagator()
	rec := tracetest.NewSpanRecorder()
	otel.SetTracerProvider(sdktrace.NewTracerProvider(sdktrace.WithSpanProcessor(rec)))
	otel.SetTextMapPropagator(propagation.TraceContext{})
	t.Cleanup(func() {
		otel.SetTracerProvider(prevTP)
		otel.SetTextMapPropagator(prevProp)
	})
	reader := newFakeReader([]byte("not a cloudevent"))
	reader.queue[0].Topic = "topic-a"
	reader.queue[0].Headers = append(reader.queue[0].Headers, traceHeader("00-4bf92f3577b34da6a3ce929d0e0e4736-00f067aa0ba902b7-01"))
	consumer := &Consumer{Name: "test consumer", Topic: "topic-a", Reader: reader, Handlers: map[string]HandlerFunc{
		"unused": func(context.Context, ce.Event) error { return nil },
	}}

	if err := consumer.Run(context.Background()); !errors.Is(err, errDrained) {
		t.Fatalf("Run = %v", err)
	}

	spans := rec.Ended()
	if len(spans) != 1 {
		t.Fatalf("spans = %d, want 1", len(spans))
	}
	span := spans[0]
	if span.Name() != "kafka.consume topic-a" || span.SpanKind() != trace.SpanKindConsumer || span.Parent().SpanID().String() != "00f067aa0ba902b7" {
		t.Errorf("span = %s %v parent %s", span.Name(), span.SpanKind(), span.Parent().SpanID())
	}
	if span.Status().Code != codes.Error {
		t.Errorf("status = %v, want the decode error recorded", span.Status())
	}
}

func traceHeader(v string) kafkago.Header {
	return kafkago.Header{Key: "traceparent", Value: []byte(v)}
}
