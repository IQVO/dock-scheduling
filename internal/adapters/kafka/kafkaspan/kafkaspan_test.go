package kafkaspan_test

import (
	"context"
	"errors"
	"testing"

	kafkago "github.com/segmentio/kafka-go"
	"go.opentelemetry.io/otel"
	"go.opentelemetry.io/otel/codes"
	"go.opentelemetry.io/otel/propagation"
	sdktrace "go.opentelemetry.io/otel/sdk/trace"
	"go.opentelemetry.io/otel/sdk/trace/tracetest"
	"go.opentelemetry.io/otel/trace"

	"github.com/claudioed/dock-scheduling/internal/adapters/kafka/kafkaspan"
)

func record(t *testing.T) *tracetest.SpanRecorder {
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

func TestTraceFlowsFromTheStoredCarrierThroughPublishToConsume(t *testing.T) {
	rec := record(t)
	writeCtx, write := otel.Tracer("test").Start(context.Background(), "write")
	stored := kafkaspan.Carrier(writeCtx)
	write.End()

	msg := kafkago.Message{Topic: "topic-a", Headers: []kafkago.Header{{Key: "content-type", Value: []byte("x")}, {Key: "traceparent", Value: []byte("stale")}}}
	kafkaspan.Produce(kafkaspan.Restore(context.Background(), stored), msg.Topic, &msg).End()
	ctx, consume := kafkaspan.Consume(context.Background(), msg)
	kafkaspan.Fail(consume, errors.New("boom\nforged"))
	consume.End()

	spans := rec.Ended()
	if len(spans) != 3 || len(msg.Headers) != 2 {
		t.Fatalf("spans = %d, headers = %v", len(spans), msg.Headers)
	}
	publish, consumed := spans[1], spans[2]
	if publish.Parent().SpanID() != write.SpanContext().SpanID() || publish.SpanKind() != trace.SpanKindProducer {
		t.Errorf("publish span is not a producer child of the write span: %+v", publish.Parent())
	}
	if consumed.Parent().SpanID() != publish.SpanContext().SpanID() || consumed.SpanKind() != trace.SpanKindConsumer {
		t.Errorf("consume span is not a consumer child of the publish span")
	}
	if consumed.Status().Code != codes.Error || consumed.Status().Description != "boomforged" {
		t.Errorf("status = %+v", consumed.Status())
	}
	if !trace.SpanContextFromContext(ctx).IsValid() {
		t.Error("the returned context carries no span")
	}
}

func TestNoSpanContextMeansNoCarrier(t *testing.T) {
	record(t)
	if got := kafkaspan.Carrier(context.Background()); got != nil {
		t.Errorf("carrier = %v, want nil so the outbox row keeps its shape", got)
	}
}
