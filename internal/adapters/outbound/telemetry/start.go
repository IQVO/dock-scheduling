package telemetry

import (
	"context"
	"log/slog"
	"os"
	"time"

	"github.com/claudioed/dock-scheduling/internal/application/errdesc"
)

// FlushTimeout bounds the flush of buffered spans and metrics at shutdown.
const FlushTimeout = 5 * time.Second

// Start runs Setup from the standard environment (OTEL_SERVICE_NAME with
// defaultName as fallback, SERVICE_VERSION, ENVIRONMENT,
// OTEL_EXPORTER_OTLP_ENDPOINT) and returns the flush every binary defers.
// Telemetry never stops a boot or fails a shutdown: both are only logged.
// Call it after slog.SetDefault and before building pools and clients.
func Start(ctx context.Context, defaultName string, getenv func(string) string, logger *slog.Logger) func() {
	shutdown, err := Setup(ctx, ServiceName(defaultName, getenv), getenv("SERVICE_VERSION"), getenv(endpointEnvVar))
	if err != nil {
		logger.WarnContext(ctx, "telemetry is disabled", "error", errdesc.Safe(err))
		return func() {}
	}
	return func() {
		flushCtx, cancel := context.WithTimeout(context.WithoutCancel(ctx), FlushTimeout)
		defer cancel()
		if err := shutdown(flushCtx); err != nil {
			logger.DebugContext(flushCtx, "telemetry flush failed", "error", errdesc.Safe(err))
		}
	}
}

// ServiceName is OTEL_SERVICE_NAME, or defaultName when unset. A nil getenv
// reads the process environment.
func ServiceName(defaultName string, getenv func(string) string) string {
	if getenv == nil {
		getenv = os.Getenv
	}
	if name := getenv("OTEL_SERVICE_NAME"); name != "" {
		return name
	}
	return defaultName
}
