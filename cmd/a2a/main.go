// Command a2a is the composition root of dock-scheduling's A2A agent
// (docs/adr/0015-a2a-inbound-adapter.md): it wires the environment into the real
// adapters (Postgres through pgx), the adapters into the SAME use cases cmd/api
// serves over REST and cmd/mcp serves over MCP, and those into the inbound A2A
// adapter, then serves Agent2Agent JSON-RPC over HTTP with the Agent Card at the
// well-known path and nothing else. It is a third, independent deployable
// beside cmd/api and cmd/mcp.
//
// The read skill appointment_options and the write skill
// book_or_reschedule_appointment run in one unit of work with the outbox rows
// of their events; this binary starts NO outbox relay and NO Kafka consumer
// (those run in cmd/api / cmd/relay), so the events of an agent's booking leave
// through the relay of the API. There is no in-memory mode and no log sink
// (fleet decision 2026-10-17). There is no auth of any kind (fleet-wide revert
// 2026-09-11): access control is the in-cluster ClusterIP boundary.
//
// Environment:
//
//	A2A_ADDR                    listen address (default :8093)
//	A2A_AGENT_URL               absolute http(s) URL of the JSON-RPC endpoint, advertised on the Agent Card (REQUIRED)
//	DATABASE_URL                Postgres DSN (REQUIRED)
//	MIGRATIONS_DATABASE_URL     direct DSN for the boot migrations (default DATABASE_URL)
//	KAFKA_BROKERS               comma-separated brokers (REQUIRED: /readyz, and the relay that drains this binary's outbox rows)
//	SHUTDOWN_DRAIN_DELAY        wait after flipping /readyz before closing (default 5s)
//	LOG_LEVEL                   debug|info|warn|error (default info)
//	OTEL_EXPORTER_OTLP_ENDPOINT, OTEL_SERVICE_NAME, SERVICE_VERSION, ENVIRONMENT  telemetry (ADR 0019)
//
// GET /readyz is 200 only while Postgres answers a ping AND a Kafka broker
// answers a topic-less metadata request; /healthz is liveness only; /metrics is
// the Prometheus scrape. The A2A endpoint is / (and /a2a); the card is
// /.well-known/agent-card.json.
package main

import (
	"context"
	"errors"
	"fmt"
	"log/slog"
	"net"
	"net/http"
	"os"
	"os/signal"
	"strings"
	"syscall"
	"time"

	"github.com/claudioed/dock-scheduling/internal/application/errdesc"

	inbounda2a "github.com/claudioed/dock-scheduling/internal/adapters/inbound/a2a"
	inboundhttp "github.com/claudioed/dock-scheduling/internal/adapters/inbound/http"
	"github.com/claudioed/dock-scheduling/internal/adapters/outbound/telemetry"
)

// shutdownTimeout bounds the HTTP server's graceful drain.
const shutdownTimeout = 10 * time.Second

func main() { os.Exit(realMain()) }

// realMain is main with a return code, so deferred cleanups run before the exit.
func realMain() int {
	if err := run(context.Background()); err != nil {
		newLogger("info").Error("dock-scheduling a2a exited with error", "error", errdesc.Safe(err))
		return 1
	}
	return 0
}

// run boots the server from the process environment and serves until
// SIGINT/SIGTERM or until ctx is cancelled (the integration test stops the real
// entry point that way). A clean stop returns nil.
func run(ctx context.Context) error { return runWith(ctx, os.Getenv, nil) }

// runWith is run with the environment and a listen hook injected: onListen, when
// set, receives the bound address once the listener is up (a test binds ":0").
func runWith(ctx context.Context, getenv func(string) string, onListen func(addr string)) error {
	boot := newLogger("info")
	cfg, err := loadConfig(getenv, boot)
	if err != nil {
		return err
	}
	logger := newLogger(cfg.logLevel)
	slog.SetDefault(logger)
	// Before any pool or client is built; deferred first, so it flushes last.
	defer telemetry.Start(ctx, "dock-scheduling-a2a", getenv, logger)()

	metrics, err := telemetry.New()
	if err != nil {
		return fmt.Errorf("metrics: %w", err)
	}
	// closeAdapters (pool.Close) is deferred FIRST so it runs LAST, after the
	// HTTP drain.
	ad, closeAdapters, err := buildAdapters(ctx, cfg, metrics, logger)
	if err != nil {
		return err
	}
	defer closeAdapters()

	readiness := newReadiness(ad.pool.Ping, cfg.brokerList)
	httpServer := &http.Server{
		Handler: newRouter(inbounda2a.Handler(inbounda2a.NewExecutor(ad.deps)),
			inbounda2a.Card(inbounda2a.Config{AgentURL: cfg.agentURL, Version: serviceVersion()}), readiness, metrics),
		ReadHeaderTimeout: 5 * time.Second,
	}
	ln, err := net.Listen("tcp", cfg.addr)
	if err != nil {
		return fmt.Errorf("listen on %s: %w", cfg.addr, err)
	}
	if onListen != nil {
		onListen(ln.Addr().String())
	}
	return serveUntilDone(ctx, logger, httpServer, ln, readiness, cfg.drainDelay)
}

// serveUntilDone serves httpServer on ln until ctx is cancelled, SIGINT or
// SIGTERM arrives, or the listener fails, then shuts down in the fleet order:
// (1) /readyz flips to 503, (2) wait the drain delay, (3) drain HTTP; the
// caller's deferred pool.Close runs after all of it.
func serveUntilDone(ctx context.Context, logger *slog.Logger, httpServer *http.Server, ln net.Listener,
	readiness *inboundhttp.Readiness, drainDelay time.Duration,
) error {
	errCh := make(chan error, 1)
	go func() {
		logger.Info("a2a agent listening (JSON-RPC over HTTP)", "addr", ln.Addr().String())
		if err := httpServer.Serve(ln); err != nil && !errors.Is(err, http.ErrServerClosed) {
			errCh <- err
		}
	}()

	sigCtx, stop := signal.NotifyContext(ctx, syscall.SIGINT, syscall.SIGTERM)
	defer stop()
	select {
	case err := <-errCh:
		return err
	case <-sigCtx.Done():
	}

	readiness.SetNotReady()
	if drainDelay > 0 {
		logger.Info("shutdown: readiness flipped to not-ready; waiting for traffic to drain", "drain_delay", drainDelay.String())
		time.Sleep(drainDelay)
	}
	shutdownCtx, cancel := context.WithTimeout(context.Background(), shutdownTimeout)
	defer cancel()
	return httpServer.Shutdown(shutdownCtx)
}

// newLogger builds the JSON logger; LOG_LEVEL debug|info|warn|warning|error
// (case-insensitive).
func newLogger(level string) *slog.Logger {
	var lvl slog.Level
	switch strings.ToLower(level) {
	case "debug":
		lvl = slog.LevelDebug
	case "warn", "warning":
		lvl = slog.LevelWarn
	case "error":
		lvl = slog.LevelError
	default:
		lvl = slog.LevelInfo
	}
	return slog.New(telemetry.WithTraceContext(slog.NewJSONHandler(os.Stdout, &slog.HandlerOptions{Level: lvl})))
}

// serviceVersion is the version the Agent Card advertises: SERVICE_VERSION is
// set by the chart from the image tag; a local run without it reports "dev".
func serviceVersion() string {
	if v := os.Getenv("SERVICE_VERSION"); v != "" {
		return v
	}
	return "dev"
}
