package main

import (
	"context"
	"net/http"
	"net/http/httptest"
	"testing"
	"time"

	"go.opentelemetry.io/otel"
	"go.opentelemetry.io/otel/codes"
	"go.opentelemetry.io/otel/propagation"
	sdktrace "go.opentelemetry.io/otel/sdk/trace"
	"go.opentelemetry.io/otel/sdk/trace/tracetest"
)

func TestSweepRunIsOneTracePropagatedToTheAPIAndFlushedBeforeTheSidecarQuits(t *testing.T) {
	prevTP, prevProp := otel.GetTracerProvider(), otel.GetTextMapPropagator()
	rec := tracetest.NewSpanRecorder()
	otel.SetTracerProvider(sdktrace.NewTracerProvider(sdktrace.WithSpanProcessor(rec)))
	otel.SetTextMapPropagator(propagation.TraceContext{})
	t.Cleanup(func() {
		otel.SetTracerProvider(prevTP)
		otel.SetTextMapPropagator(prevProp)
	})
	var order []string
	var traceparent string
	api := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		traceparent = r.Header.Get("traceparent")
		w.WriteHeader(http.StatusBadRequest)
	}))
	defer api.Close()
	quit := httptest.NewServer(http.HandlerFunc(func(http.ResponseWriter, *http.Request) { order = append(order, "quit") }))
	defer quit.Close()

	var backoffs []time.Duration
	r := testRunner(&backoffs)
	r.client = &http.Client{Transport: tracedTransport(http.DefaultTransport)}
	r.flush = func() { order = append(order, "flush") }
	code := r.runMain(context.Background(), env(map[string]string{"SWEEP_URL": api.URL, "SIDECAR_QUIT_URL": quit.URL + "/quitquitquit"}))

	if code != exitFailed || len(order) != 2 || order[0] != "flush" || order[1] != "quit" {
		t.Fatalf("code = %d, order = %v", code, order)
	}
	spans := rec.Ended()
	if len(spans) != 2 {
		t.Fatalf("spans = %d, want the POST client span and sweep.run", len(spans))
	}
	post, run := spans[0], spans[1]
	if run.Name() != "sweep.run" || run.Status().Code != codes.Error || post.Parent().SpanID() != run.SpanContext().SpanID() {
		t.Errorf("run = %s %v, post parent = %v", run.Name(), run.Status(), post.Parent().SpanID())
	}
	want := "00-" + post.SpanContext().TraceID().String() + "-" + post.SpanContext().SpanID().String() + "-01"
	if traceparent != want {
		t.Errorf("traceparent = %q, want %q", traceparent, want)
	}
}
