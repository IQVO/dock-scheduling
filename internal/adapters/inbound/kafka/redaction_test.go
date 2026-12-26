package kafka

import (
	"bytes"
	"context"
	"errors"
	"fmt"
	"log/slog"
	"strings"
	"testing"

	ce "github.com/cloudevents/sdk-go/v2/event"
	"go.opentelemetry.io/otel"
	sdktrace "go.opentelemetry.io/otel/sdk/trace"
	"go.opentelemetry.io/otel/sdk/trace/tracetest"
	"go.opentelemetry.io/otel/trace/noop"
)

// A payload that can never be applied must not be quoted by the log, the
// consume span or the dead-letter cause.
func TestPoisonPayloadIsNeverQuoted(t *testing.T) {
	rec := tracetest.NewSpanRecorder()
	otel.SetTracerProvider(sdktrace.NewTracerProvider(sdktrace.WithSpanProcessor(rec)))
	t.Cleanup(func() { otel.SetTracerProvider(noop.NewTracerProvider()) })

	type data struct {
		At string `json:"at"`
		N  int    `json:"n"`
	}
	envelope := `{"specversion":"1.0","id":"e1","source":"/s","type":"t","datacontenttype":"application/json","data":%s}`
	cases := map[string]string{
		"data does not decode": fmt.Sprintf(envelope, `{"at":"","n":"s3cret"}`),
		"bad timestamp":        fmt.Sprintf(envelope, `{"at":"s3cret","n":1}`),
		"bad envelope time":    `{"specversion":"1.0","id":"e1","source":"/s","type":"t","time":"s3cret"}`,
		"bad specversion":      `{"specversion":"s3cret","id":"e1","source":"/s","type":"t"}`,
	}
	for name, value := range cases {
		t.Run(name, func(t *testing.T) {
			rec.Reset()
			var logs bytes.Buffer
			logger := slog.New(slog.NewJSONHandler(&logs, nil))
			dlq := &fakeDLQ{}
			consumer := &Consumer{Name: "c", Topic: "topic-a", Reader: newFakeReader([]byte(value)), DLQ: dlq, Logger: logger,
				Handlers: map[string]HandlerFunc{"t": typed(logger, func(_ context.Context, e ce.Event, d data) error {
					_, err := when(e, "at", d.At)
					return err
				})}}
			if err := consumer.Run(context.Background()); !errors.Is(err, errDrained) {
				t.Fatalf("Run = %v", err)
			}
			out := logs.String() + strings.Join(dlq.causes, " ")
			for _, s := range rec.Ended() {
				out += s.Status().Description
				for _, ev := range s.Events() {
					out += fmt.Sprint(ev.Attributes)
				}
			}
			if strings.Contains(out, "s3cret") {
				t.Errorf("payload value leaked: %s", out)
			}
		})
	}
}
