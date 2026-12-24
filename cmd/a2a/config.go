package main

import (
	"errors"
	"fmt"
	"log/slog"
	"net/url"
	"strings"
	"time"

	"github.com/claudioed/dock-scheduling/internal/adapters/outbound/postgres"
	"github.com/claudioed/dock-scheduling/internal/config"
)

// The listen address and the card URL variables; defaultA2AAddr is the fleet's
// A2A port (8080 api, 8090 mcp, 8091 projector admin, 8092 reports, 8094 relay
// admin).
const (
	envA2AAddr     = "A2A_ADDR"
	envAgentURL    = "A2A_AGENT_URL"
	defaultA2AAddr = ":8093"
)

// a2aConfig is the A2A agent's boot configuration.
type a2aConfig struct {
	addr          string
	agentURL      string
	databaseURL   string
	migrationsURL string
	brokers       string
	brokerList    []string
	logLevel      string
	drainDelay    time.Duration
}

// errNoAgentURL is the boot error of a missing A2A_AGENT_URL: the Agent Card
// must advertise the absolute URL clients dial (ADR 0015).
var errNoAgentURL = errors.New(envAgentURL + " is required: the Agent Card must advertise the absolute URL of this agent's JSON-RPC endpoint (ADR 0015), e.g. http://<release>-a2a.<ns>.svc.cluster.local:8093/")

// checkAgentURL validates A2A_AGENT_URL: an absolute http(s) URL. The card is
// the discovery contract -- a relative or schemeless URL is a misconfiguration
// every client would hit, so it is refused at boot, never silently served.
func checkAgentURL(raw string) error {
	if raw == "" {
		return errNoAgentURL
	}
	u, err := url.Parse(raw)
	if err != nil || (u.Scheme != "http" && u.Scheme != "https") || u.Host == "" {
		return fmt.Errorf("%s=%q is not an absolute http(s) URL: the Agent Card must advertise the endpoint clients dial (ADR 0015)", envAgentURL, raw)
	}
	return nil
}

// loadConfig reads the environment. There is no in-memory mode (fleet decision
// 2026-10-17): a missing DATABASE_URL, KAFKA_BROKERS or A2A_AGENT_URL is a boot
// error naming the variable, and every missing variable is named at once.
// KAFKA_BROKERS is required although this binary starts no relay and no
// consumer: the write skill enqueues outbox rows that the relay of cmd/api (or
// cmd/relay) drains, and /readyz reports the broker like the API's, so a
// deployment without Kafka refuses to boot instead of accepting bookings whose
// events never leave.
func loadConfig(getenv func(string) string, logger *slog.Logger) (a2aConfig, error) {
	cfg := a2aConfig{
		addr:        getenv(envA2AAddr),
		agentURL:    strings.TrimSpace(getenv(envAgentURL)),
		databaseURL: getenv(postgres.EnvDatabaseURL),
		brokers:     strings.TrimSpace(getenv(config.EnvKafkaBrokers)),
		logLevel:    getenv(config.EnvLogLevel),
	}
	var errs []error
	if err := checkAgentURL(cfg.agentURL); err != nil {
		errs = append(errs, err)
	}
	if cfg.databaseURL == "" {
		errs = append(errs, fmt.Errorf("%s is required: the Postgres URL (there is no in-memory mode)", postgres.EnvDatabaseURL))
	}
	cfg.brokerList = config.Brokers(cfg.brokers)
	if len(cfg.brokerList) == 0 {
		errs = append(errs, fmt.Errorf("%s is required: the comma-separated Kafka bootstrap servers the outbox relay publishes the events of these writes to, and /readyz", config.EnvKafkaBrokers))
	}
	if err := errors.Join(errs...); err != nil {
		return a2aConfig{}, err
	}
	if cfg.addr == "" {
		cfg.addr = defaultA2AAddr
	}
	cfg.migrationsURL = postgres.MigrationsURL(getenv)
	cfg.drainDelay = config.ShutdownDrain(getenv(config.EnvShutdownDrain), logger)
	return cfg, nil
}
