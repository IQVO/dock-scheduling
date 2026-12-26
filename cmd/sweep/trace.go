package main

import (
	"net/http"
	"strings"

	"go.opentelemetry.io/contrib/instrumentation/net/http/otelhttp"
)

// tracerName is the OTel instrumentation scope of the sweep run span.
const tracerName = "github.com/claudioed/dock-scheduling/cmd/sweep"

// tracedTransport gives the sweep POST a client span and the W3C headers, so
// the API's spans join the run's trace. The sidecar quit is not a call of this
// service and is sent after the flush, so it is not traced.
func tracedTransport(base http.RoundTripper) http.RoundTripper {
	return otelhttp.NewTransport(base, otelhttp.WithFilter(func(r *http.Request) bool {
		return !strings.HasSuffix(r.URL.Path, "/quitquitquit")
	}))
}
