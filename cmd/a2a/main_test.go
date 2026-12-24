package main

import (
	"context"
	"encoding/json"
	"errors"
	"io"
	"log/slog"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
	"time"

	"github.com/a2aproject/a2a-go/v2/a2a"

	inbounda2a "github.com/claudioed/dock-scheduling/internal/adapters/inbound/a2a"
	inboundhttp "github.com/claudioed/dock-scheduling/internal/adapters/inbound/http"
	"github.com/claudioed/dock-scheduling/internal/adapters/outbound/telemetry"
)

func quiet() *slog.Logger { return slog.New(slog.NewTextHandler(io.Discard, nil)) }

func envOf(m map[string]string) func(string) string { return func(k string) string { return m[k] } }

const testAgentURL = "http://dock-scheduling-a2a.warehouse-systems.svc.cluster.local:8093/"

// validEnv is the smallest complete environment of a deployment.
func validEnv(extra map[string]string) map[string]string {
	env := map[string]string{"DATABASE_URL": "postgres://app", "KAFKA_BROKERS": "k:9092", "A2A_AGENT_URL": testAgentURL}
	for k, v := range extra {
		env[k] = v
	}
	return env
}

func TestLoadConfigNamesEveryMissingVariable(t *testing.T) {
	_, err := loadConfig(envOf(nil), quiet())
	if err == nil {
		t.Fatal("an empty environment must be a boot error")
	}
	for _, name := range []string{"DATABASE_URL", "KAFKA_BROKERS", "A2A_AGENT_URL"} {
		if !strings.Contains(err.Error(), name) {
			t.Errorf("error %q does not name %s", err, name)
		}
	}
	if !strings.Contains(err.Error(), "no in-memory mode") {
		t.Errorf("error %q does not say there is no in-memory mode", err)
	}

	for missing, others := range map[string][]string{
		"DATABASE_URL":  {"KAFKA_BROKERS", "A2A_AGENT_URL"},
		"KAFKA_BROKERS": {"DATABASE_URL", "A2A_AGENT_URL"},
		"A2A_AGENT_URL": {"DATABASE_URL", "KAFKA_BROKERS"},
	} {
		env := validEnv(nil)
		delete(env, missing)
		_, err = loadConfig(envOf(env), quiet())
		if err == nil || !strings.Contains(err.Error(), missing) {
			t.Fatalf("only %s is missing, got %v", missing, err)
		}
		for _, other := range others {
			if strings.Contains(err.Error(), other) {
				t.Errorf("error %q names %s, which is set", err, other)
			}
		}
	}
	_, err = loadConfig(envOf(validEnv(map[string]string{"KAFKA_BROKERS": " , "})), quiet())
	if err == nil || !strings.Contains(err.Error(), "KAFKA_BROKERS") {
		t.Errorf("blank brokers are missing brokers, got %v", err)
	}
}

// The card is the discovery contract: a relative, schemeless or hostless URL is
// a misconfiguration every client would hit, so it is a boot error.
func TestLoadConfigRefusesAnAgentURLThatIsNotAbsoluteHTTP(t *testing.T) {
	for _, bad := range []string{"/a2a", "dock-scheduling-a2a:8093", "ftp://host/", "http://", "http//host", "://x"} {
		_, err := loadConfig(envOf(validEnv(map[string]string{"A2A_AGENT_URL": bad})), quiet())
		if err == nil || !strings.Contains(err.Error(), "A2A_AGENT_URL") || !strings.Contains(err.Error(), "absolute http(s) URL") {
			t.Errorf("A2A_AGENT_URL=%q: err = %v, want a boot error naming A2A_AGENT_URL", bad, err)
		}
	}
	for _, good := range []string{testAgentURL, "https://agents.example.com/api/a2a/dock-scheduling"} {
		cfg, err := loadConfig(envOf(validEnv(map[string]string{"A2A_AGENT_URL": " " + good + " "})), quiet())
		if err != nil || cfg.agentURL != good {
			t.Errorf("A2A_AGENT_URL=%q: cfg %q err %v", good, cfg.agentURL, err)
		}
	}
}

func TestLoadConfigDefaultsAndOverrides(t *testing.T) {
	cfg, err := loadConfig(envOf(validEnv(map[string]string{"KAFKA_BROKERS": "k1:9092, k2:9092"})), quiet())
	if err != nil {
		t.Fatal(err)
	}
	if cfg.addr != ":8093" || cfg.databaseURL != "postgres://app" || cfg.migrationsURL != "postgres://app" {
		t.Errorf("defaults = %+v", cfg)
	}
	if len(cfg.brokerList) != 2 || cfg.brokerList[1] != "k2:9092" {
		t.Errorf("brokers = %v", cfg.brokerList)
	}
	if cfg.drainDelay != 5*time.Second {
		t.Errorf("drain = %v", cfg.drainDelay)
	}

	cfg, err = loadConfig(envOf(validEnv(map[string]string{
		"DATABASE_URL": "postgres://pgbouncer", "MIGRATIONS_DATABASE_URL": "postgres://direct",
		"A2A_ADDR": ":9999", "SHUTDOWN_DRAIN_DELAY": "0", "LOG_LEVEL": "debug",
	})), quiet())
	if err != nil {
		t.Fatal(err)
	}
	if cfg.addr != ":9999" || cfg.migrationsURL != "postgres://direct" || cfg.databaseURL != "postgres://pgbouncer" || cfg.drainDelay != 0 || cfg.logLevel != "debug" {
		t.Errorf("overrides = %+v", cfg)
	}
}

// runWith refuses to boot on a bad environment before anything is opened.
func TestRunWithRefusesToBootWithoutItsInfrastructure(t *testing.T) {
	err := runWith(context.Background(), envOf(nil), func(string) { t.Error("must not listen") })
	for _, name := range []string{"DATABASE_URL", "KAFKA_BROKERS", "A2A_AGENT_URL"} {
		if err == nil || !strings.Contains(err.Error(), name) {
			t.Fatalf("err = %v, want a boot error naming %s", err, name)
		}
	}
}

func get(h http.Handler, path string) *httptest.ResponseRecorder {
	rec := httptest.NewRecorder()
	h.ServeHTTP(rec, httptest.NewRequest(http.MethodGet, path, nil))
	return rec
}

func marker(body string) http.Handler {
	return http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) { _, _ = w.Write([]byte(body)) })
}

func okReadiness() *inboundhttp.Readiness {
	return inboundhttp.NewReadiness(time.Millisecond, time.Second, inboundhttp.Dependency{Name: "postgres", Check: func(context.Context) error { return nil }})
}

func testCard() *a2a.AgentCard {
	return inbounda2a.Card(inbounda2a.Config{AgentURL: testAgentURL, Version: "test"})
}

func TestRouterServesProbesTheCardAndTheAgentOnBothPaths(t *testing.T) {
	r := newRouter(marker("a2a"), testCard(), okReadiness(), nil)
	if rec := get(r, "/healthz"); rec.Code != 200 || strings.TrimSpace(rec.Body.String()) != `{"status":"ok"}` {
		t.Errorf("healthz = %d %s", rec.Code, rec.Body)
	}
	if rec := get(r, "/readyz"); rec.Code != 200 || strings.TrimSpace(rec.Body.String()) != `{"status":"ready"}` {
		t.Errorf("readyz = %d %s", rec.Code, rec.Body)
	}
	for _, path := range []string{"/a2a", "/"} {
		if rec := get(r, path); rec.Code != 200 || rec.Body.String() != "a2a" {
			t.Errorf("GET %s = %d %q, want the A2A handler", path, rec.Code, rec.Body)
		}
	}
	for _, path := range []string{"/a2a/anything", "/mcp", "/other"} {
		if rec := get(r, path); rec.Code != http.StatusNotFound {
			t.Errorf("GET %s = %d, want 404: only / and /a2a are the agent", path, rec.Code)
		}
	}
	if rec := get(r, "/metrics"); rec.Code != http.StatusNotFound {
		t.Errorf("without metrics /metrics is not served, got %d", rec.Code)
	}
}

func TestRouterServesTheCardAtTheWellKnownPath(t *testing.T) {
	rec := get(newRouter(marker("a2a"), testCard(), okReadiness(), nil), "/.well-known/agent-card.json")
	if rec.Code != 200 || !strings.Contains(rec.Header().Get("Content-Type"), "json") {
		t.Fatalf("card = %d %q", rec.Code, rec.Header().Get("Content-Type"))
	}
	var card a2a.AgentCard
	if err := json.Unmarshal(rec.Body.Bytes(), &card); err != nil {
		t.Fatalf("card is not JSON: %v", err)
	}
	if card.Name != "dock-scheduling" || len(card.Skills) != 2 || len(card.SupportedInterfaces) != 1 || card.SupportedInterfaces[0].URL != testAgentURL {
		t.Errorf("card = %q, %d skills, interfaces %+v", card.Name, len(card.Skills), card.SupportedInterfaces)
	}
}

func TestReadyzReportsDrainingAndFailingDependencies(t *testing.T) {
	down := errors.New("broker unreachable")
	readiness := inboundhttp.NewReadiness(time.Millisecond, time.Second,
		inboundhttp.Dependency{Name: "postgres", Check: func(context.Context) error { return nil }},
		inboundhttp.Dependency{Name: "kafka", Check: func(context.Context) error { return down }},
	)
	r := newRouter(marker("a2a"), testCard(), readiness, nil)
	rec := get(r, "/readyz")
	if rec.Code != http.StatusServiceUnavailable || !strings.Contains(rec.Body.String(), `"failing":["kafka"]`) || !strings.Contains(rec.Body.String(), "unavailable") {
		t.Errorf("failing dependency = %d %s", rec.Code, rec.Body)
	}
	if h := rec.Header().Get("Content-Type"); h != "application/json" {
		t.Errorf("content type = %q", h)
	}

	ready := okReadiness()
	drain := newRouter(marker("a2a"), testCard(), ready, nil)
	ready.SetNotReady()
	if rec := get(drain, "/readyz"); rec.Code != http.StatusServiceUnavailable || strings.TrimSpace(rec.Body.String()) != `{"status":"not_ready"}` {
		t.Errorf("draining = %d %s", rec.Code, rec.Body)
	}
	if rec := get(drain, "/healthz"); rec.Code != 200 {
		t.Errorf("liveness must not flip on drain, got %d", rec.Code)
	}
}

func TestRouterObservesByRoutePattern(t *testing.T) {
	metrics, err := telemetry.New()
	if err != nil {
		t.Fatal(err)
	}
	r := newRouter(marker("a2a"), testCard(), okReadiness(), metrics)
	get(r, "/a2a")
	get(r, "/")
	get(r, "/other-path-with-an-id-123")
	get(r, "/healthz")

	scrape := get(r, "/metrics").Body.String()
	for _, want := range []string{
		`dock_scheduling_http_requests_total{method="GET",route="/a2a",status="200"} 1`,
		`dock_scheduling_http_requests_total{method="GET",route="/",status="200"} 1`,
		`dock_scheduling_http_requests_total{method="GET",route="/healthz",status="200"} 1`,
	} {
		if !strings.Contains(scrape, want) {
			t.Errorf("metrics lack %q:\n%s", want, grep(scrape, "dock_scheduling_http_requests_total"))
		}
	}
	if strings.Contains(scrape, "other-path-with-an-id") {
		t.Error("a raw path leaked into a metric label")
	}
}

func grep(text, needle string) string {
	var out []string
	for _, l := range strings.Split(text, "\n") {
		if strings.Contains(l, needle) {
			out = append(out, l)
		}
	}
	return strings.Join(out, "\n")
}

func TestRouterSurvivesAPanickingHandler(t *testing.T) {
	r := newRouter(http.HandlerFunc(func(http.ResponseWriter, *http.Request) { panic("boom") }), testCard(), okReadiness(), nil)
	if rec := get(r, "/a2a"); rec.Code != http.StatusInternalServerError {
		t.Errorf("status = %d, want 500", rec.Code)
	}
	if rec := get(r, "/healthz"); rec.Code != 200 {
		t.Errorf("the router is dead after a panic: %d", rec.Code)
	}
}

func TestNewLoggerLevels(t *testing.T) {
	for level, want := range map[string]slog.Level{"debug": slog.LevelDebug, "WARN": slog.LevelWarn, "warning": slog.LevelWarn, "error": slog.LevelError, "": slog.LevelInfo, "nonsense": slog.LevelInfo} {
		if !newLogger(level).Enabled(context.Background(), want) || (want > slog.LevelDebug && newLogger(level).Enabled(context.Background(), want-1)) {
			t.Errorf("level %q: not exactly %v", level, want)
		}
	}
}
