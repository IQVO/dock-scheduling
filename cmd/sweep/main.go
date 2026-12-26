// Command sweep is the entrypoint of the no-show sweep CronJob (the model's
// NoShowSweep policy: POST /no-show-sweeps on cmd/api marks BOOKED
// appointments past window_end + no_show_grace as NO_SHOW). Nothing in this
// service calls the endpoint on a timer, by design — the Kubernetes CronJob
// is the external scheduler. It POSTs the sweep endpoint of this release's
// own Service with a per-attempt timeout and a bounded, backed-off retry,
// exits non-zero when it gives up, and asks the Istio sidecar to quit on
// EVERY exit path, so an unavailable or rolling API fails the Job fast
// instead of hanging it until activeDeadlineSeconds.
//
// Configuration (all from the environment, rendered by the chart):
//
//	SWEEP_URL              endpoint to POST (required)
//	SWEEP_REQUEST_TIMEOUT  per-attempt timeout, Go duration (default 15s)
//	SWEEP_MAX_ATTEMPTS     attempts before giving up (default 4)
//	SWEEP_RETRY_BACKOFF    first backoff, doubled per attempt (default 1s)
//	SWEEP_MAX_BACKOFF      backoff cap (default 8s)
//	LOG_LEVEL, OTEL_*      logging and telemetry (the run is one "sweep.run" trace)
//	SIDECAR_QUIT_URL       Istio quit endpoint (default
//	                       http://127.0.0.1:15020/quitquitquit; empty disables)
package main

import (
	"context"
	"log/slog"
	"net/http"
	"os"

	"github.com/claudioed/dock-scheduling/internal/adapters/outbound/telemetry"
)

func main() {
	ctx := context.Background()
	logger := newLogger(os.Getenv("LOG_LEVEL"))
	slog.SetDefault(logger)
	flush := telemetry.Start(ctx, "dock-scheduling-sweep", os.Getenv, logger)
	r := runner{client: &http.Client{Transport: tracedTransport(http.DefaultTransport)}, logger: logger, sleep: sleepCtx, flush: flush}
	os.Exit(r.runMain(ctx, os.LookupEnv))
}
