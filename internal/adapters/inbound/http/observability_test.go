package http_test

import (
	"net/http"
	"net/http/httptest"
	"testing"

	"go.opentelemetry.io/otel"
	sdktrace "go.opentelemetry.io/otel/sdk/trace"
	"go.opentelemetry.io/otel/sdk/trace/tracetest"

	inboundhttp "github.com/claudioed/dock-scheduling/internal/adapters/inbound/http"
)

// Both REST routers carry the observability chain; probes stay out of traces.
func TestRoutersTraceRequestsButNotProbes(t *testing.T) {
	prev := otel.GetTracerProvider()
	rec := tracetest.NewSpanRecorder()
	otel.SetTracerProvider(sdktrace.NewTracerProvider(sdktrace.WithSpanProcessor(rec)))
	t.Cleanup(func() { otel.SetTracerProvider(prev) })

	for name, router := range map[string]http.Handler{
		"api":     inboundhttp.NewRouter(&inboundhttp.Server{}),
		"reports": inboundhttp.NewReportsRouter(&inboundhttp.ReportsServer{}),
	} {
		before := len(rec.Ended())
		for _, path := range []string{"/healthz", "/readyz", "/nope"} {
			router.ServeHTTP(httptest.NewRecorder(), httptest.NewRequest(http.MethodGet, path, nil))
		}
		if got := len(rec.Ended()) - before; got != 1 {
			t.Errorf("%s: %d spans, want 1 (probes excluded)", name, got)
		}
	}
}
