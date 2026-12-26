// Package kafkaspan is the Kafka side of the trace context: the producer and
// consumer spans and the W3C headers that join them, plus the map form the
// transactional outbox persists between the write and the publish.
package kafkaspan

import (
	"context"
	"strings"

	"github.com/claudioed/dock-scheduling/internal/application/errdesc"

	kafkago "github.com/segmentio/kafka-go"
	"go.opentelemetry.io/otel"
	"go.opentelemetry.io/otel/codes"
	"go.opentelemetry.io/otel/propagation"
	semconv "go.opentelemetry.io/otel/semconv/v1.43.0"
	"go.opentelemetry.io/otel/trace"
)

const tracerName = "github.com/claudioed/dock-scheduling/internal/adapters/kafka/kafkaspan"

// Carrier is the trace context of ctx as the header map to persist, nil when
// there is nothing to propagate.
func Carrier(ctx context.Context) map[string]string {
	c := propagation.MapCarrier{}
	otel.GetTextMapPropagator().Inject(ctx, c)
	if len(c) == 0 {
		return nil
	}
	return c
}

// Restore returns ctx with the persisted trace context as remote parent.
func Restore(ctx context.Context, carrier map[string]string) context.Context {
	if len(carrier) == 0 {
		return ctx
	}
	return otel.GetTextMapPropagator().Extract(ctx, propagation.MapCarrier(carrier))
}

// Produce opens the producer span of one message about to be published and
// writes its context into the message headers, replacing any carried ones. The
// caller ends the span once the write returned (Fail it on an error).
func Produce(ctx context.Context, topic string, msg *kafkago.Message) trace.Span {
	ctx, span := start(ctx, "kafka.publish "+topic, topic, "send", trace.SpanKindProducer)
	for k, v := range Carrier(ctx) {
		msg.Headers = setHeader(msg.Headers, k, v)
	}
	return span
}

// Consume opens the consumer span of one fetched message, parented on the
// producer context in its headers.
func Consume(ctx context.Context, msg kafkago.Message) (context.Context, trace.Span) {
	carrier := map[string]string{}
	for _, h := range msg.Headers {
		carrier[h.Key] = string(h.Value)
	}
	return start(Restore(ctx, carrier), "kafka.consume "+msg.Topic, msg.Topic, "process", trace.SpanKindConsumer)
}

// Fail records err on span. CR and LF are stripped: the text can carry values
// of an external event.
func Fail(span trace.Span, err error) {
	text := strings.NewReplacer("\r", "", "\n", "").Replace(errdesc.Safe(err))
	span.AddEvent("exception", trace.WithAttributes(semconv.ExceptionMessage(text)))
	span.SetStatus(codes.Error, text)
}

func start(ctx context.Context, name, topic, operation string, kind trace.SpanKind) (context.Context, trace.Span) {
	return otel.Tracer(tracerName).Start(ctx, name,
		trace.WithSpanKind(kind),
		trace.WithAttributes(
			semconv.MessagingSystemKafka,
			semconv.MessagingDestinationName(topic),
			semconv.MessagingOperationName(operation),
		),
	)
}

// setHeader returns a copy of headers with key set to value: the input slice
// may be shared with the message being dead-lettered.
func setHeader(headers []kafkago.Header, key, value string) []kafkago.Header {
	out := make([]kafkago.Header, 0, len(headers)+1)
	for _, h := range headers {
		if h.Key != key {
			out = append(out, h)
		}
	}
	return append(out, kafkago.Header{Key: key, Value: []byte(value)})
}
