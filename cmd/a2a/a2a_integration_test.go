//go:build integration

package main

import (
	"context"
	"encoding/json"
	"io"
	"net/http"
	"strings"
	"testing"
	"time"

	"github.com/a2aproject/a2a-go/v2/a2a"
	"github.com/a2aproject/a2a-go/v2/a2aclient"
	tckafka "github.com/testcontainers/testcontainers-go/modules/kafka"

	inbounda2a "github.com/claudioed/dock-scheduling/internal/adapters/inbound/a2a"
	outboundkafka "github.com/claudioed/dock-scheduling/internal/adapters/outbound/kafka"
	"github.com/claudioed/dock-scheduling/internal/adapters/outbound/postgres"
	"github.com/claudioed/dock-scheduling/internal/domain/shared"
	"github.com/claudioed/dock-scheduling/internal/testing/kafkatest"
	"github.com/claudioed/dock-scheduling/internal/testing/pgtest"
)

// The REAL composition root against REAL infrastructure, both from
// testcontainers: runWith reads the environment exactly as in production,
// migrates a fresh Postgres and serves A2A JSON-RPC over HTTP. The client is
// the official SDK over the wire; the assertions are the Postgres rows: the
// write skill leaves its aggregate, its UNPUBLISHED outbox rows (the relay
// stays in cmd/api) and its idempotency key in one transaction. The Kafka
// broker comes from internal/testing/kafkatest (testcontainers-go/modules/kafka,
// referenced here so the module import stays reachable from this Kafka-touching
// file).
var _ = tckafka.Run

const (
	door = "WH1-DOCK-IN-01"
	asn  = "ASN-IT-1"
	asn2 = "ASN-IT-2"

	// configuredAgentURL is what the deployment tells the card to advertise.
	configuredAgentURL = "http://dock-scheduling-a2a.warehouse-systems.svc.cluster.local:8093/"
)

// server is a started cmd/a2a.
type server struct {
	base string
	stop context.CancelFunc
	done chan error
}

// startA2A boots runWith with the environment of a deployment and waits until
// the listener answers /healthz.
func startA2A(t *testing.T, databaseURL string, brokers []string) *server {
	t.Helper()
	env := map[string]string{
		"A2A_ADDR": "127.0.0.1:0", "A2A_AGENT_URL": configuredAgentURL, "DATABASE_URL": databaseURL, "KAFKA_BROKERS": strings.Join(brokers, ","),
		"SHUTDOWN_DRAIN_DELAY": "0s",
	}
	ctx, stop := context.WithCancel(context.Background())
	s := &server{stop: stop, done: make(chan error, 1)}
	bound := make(chan string, 1)
	go func() { s.done <- runWith(ctx, envOf(env), func(addr string) { bound <- addr }) }()
	t.Cleanup(func() {
		stop()
		select {
		case <-s.done:
		case <-time.After(60 * time.Second):
			t.Error("runWith did not return after the context was cancelled")
		}
	})
	select {
	case addr := <-bound:
		s.base = "http://" + addr
	case err := <-s.done:
		t.Fatalf("cmd/a2a exited during boot: %v", err)
	case <-time.After(90 * time.Second):
		t.Fatal("cmd/a2a did not start listening within 90s")
	}
	return s
}

func (s *server) status(t *testing.T, path string) int {
	t.Helper()
	resp, err := http.Get(s.base + path)
	if err != nil {
		return 0
	}
	defer func() { _ = resp.Body.Close() }()
	_, _ = io.Copy(io.Discard, resp.Body)
	return resp.StatusCode
}

func waitFor(t *testing.T, what string, deadline time.Duration, cond func() bool) {
	t.Helper()
	end := time.Now().Add(deadline)
	for time.Now().Before(end) {
		if cond() {
			return
		}
		time.Sleep(100 * time.Millisecond)
	}
	t.Fatalf("timed out waiting for %s", what)
}

func count(t *testing.T, databaseURL, sql string, args ...any) int {
	t.Helper()
	pool := pgtest.Open(t, databaseURL)
	var n int
	if err := pool.QueryRow(context.Background(), sql, args...).Scan(&n); err != nil {
		t.Fatalf("%s: %v", sql, err)
	}
	return n
}

// seedReferenceData fills the local copies the Kafka consumers fill in
// production: the facility layout's door and inbound-receiving's ASNs.
func seedReferenceData(t *testing.T, databaseURL string) {
	t.Helper()
	ctx := context.Background()
	pool := pgtest.Open(t, databaseURL)
	doors := postgres.NewDoorStore(pool)
	if err := doors.UpsertZone(ctx, "zone-WH1-in", "WH1"); err != nil {
		t.Fatal(err)
	}
	if err := doors.UpsertDoor(ctx, door, "zone-WH1-in", shared.DockFlow("Inbound"), ""); err != nil {
		t.Fatal(err)
	}
	for _, n := range []string{asn, asn2} {
		if err := postgres.NewAsnStore(pool).Register(ctx, n, time.Now()); err != nil {
			t.Fatal(err)
		}
	}
}

// journey is the state the steps of TestA2A_RealPostgres share.
type journey struct {
	srv         *server
	client      *a2aclient.Client
	databaseURL string
	start, end  time.Time
	apptID      string
}

// wireProblem and wireAnswer are TEST-LOCAL copies of the answer contract.
type wireProblem struct {
	Type   string `json:"type"`
	Status int    `json:"status"`
}

type wireAnswer struct {
	Skill string `json:"skill"`
	Data  struct {
		Options *struct {
			Doors []struct {
				DoorCode    string `json:"doorCode"`
				Found       bool   `json:"found"`
				FreeWindows []struct {
					Start time.Time `json:"start"`
					End   time.Time `json:"end"`
				} `json:"freeWindows"`
			} `json:"doors"`
		} `json:"appointmentOptions"`
		Change *struct {
			Operation   string `json:"operation"`
			Appointment struct {
				AppointmentID string    `json:"appointmentId"`
				State         string    `json:"state"`
				Version       int64     `json:"version"`
				SiteID        string    `json:"siteId"`
				WindowStart   time.Time `json:"windowStart"`
			} `json:"appointment"`
			InitiatedBy struct {
				Via        string `json:"via"`
				ProposalID string `json:"proposalId"`
				ApprovedBy string `json:"approvedBy"`
				AgentID    string `json:"agentId"`
			} `json:"initiatedBy"`
			Replayed bool `json:"replayed"`
		} `json:"appointmentChange"`
	} `json:"data"`
	Problem *wireProblem `json:"problem"`
}

func (j *journey) call(t *testing.T, skill string, args map[string]any) wireAnswer {
	t.Helper()
	part := a2a.NewDataPart(map[string]any{"skill": skill, "arguments": args})
	resp, err := j.client.SendMessage(context.Background(), &a2a.SendMessageRequest{Message: a2a.NewMessage(a2a.MessageRoleUser, part)})
	if err != nil {
		t.Fatalf("%s: SendMessage: %v", skill, err)
	}
	msg, ok := resp.(*a2a.Message)
	if !ok || len(msg.Parts) == 0 {
		t.Fatalf("%s: reply = %T", skill, resp)
	}
	data, ok := msg.Parts[0].Content.(a2a.Data)
	if !ok {
		t.Fatalf("%s: first reply part is %T, want data", skill, msg.Parts[0].Content)
	}
	raw, _ := json.Marshal(data.Value)
	var out wireAnswer
	if err := json.Unmarshal(raw, &out); err != nil {
		t.Fatalf("%s: reply is not the envelope: %v (%s)", skill, err, raw)
	}
	return out
}

func (j *journey) bookArgs(key string, extra map[string]any) map[string]any {
	args := map[string]any{
		"operation": "book", "direction": "INBOUND", "doorCode": door, "carrier": "ACME Freight", "carrierScac": "ACMF",
		"windowStart": j.start.Format(time.RFC3339), "windowEnd": j.end.Format(time.RFC3339),
		"asnNumbers": []string{asn}, "expectedSealNumber": "SEAL-77120",
		"idempotencyKey": key, "proposalId": "prop-1", "approvedBy": "planner-7", "agentId": "carrier-agent",
	}
	for k, v := range extra {
		args[k] = v
	}
	return args
}

// TestA2A_RealPostgres boots the entry point once and drives it over HTTP:
// probes, the card, then options and a booking life with every row asserted in
// Postgres.
func TestA2A_RealPostgres(t *testing.T) {
	brokers := kafkatest.Brokers(t)
	kafkatest.CreateTopic(t, outboundkafka.TopicEvents)
	kafkatest.CreateTopic(t, outboundkafka.TopicAnalytics)
	databaseURL := pgtest.URL(t)
	seedReferenceData(t, databaseURL)
	srv := startA2A(t, databaseURL, brokers)
	waitFor(t, "/readyz to be ready", 30*time.Second, func() bool { return srv.status(t, "/readyz") == http.StatusOK })

	// The client dials the bound address; the card the server serves still
	// advertises the configured URL (checked in the card step).
	card := inbounda2a.Card(inbounda2a.Config{AgentURL: srv.base + "/", Version: "it"})
	client, err := a2aclient.NewFromCard(context.Background(), card)
	if err != nil {
		t.Fatalf("NewFromCard: %v", err)
	}
	start := time.Now().UTC().Add(48 * time.Hour).Truncate(time.Hour)
	j := &journey{srv: srv, client: client, databaseURL: databaseURL, start: start, end: start.Add(2 * time.Hour)}

	t.Run("probes answer", j.probes)
	t.Run("the card is served and advertises the configured URL and two skills with authority", j.card)
	t.Run("the JSON-RPC endpoint is on both paths", j.bothPaths)
	t.Run("appointment_options reads and writes nothing", j.options)
	t.Run("a booking writes the aggregate, the outbox rows and the idempotency key", j.book)
	t.Run("the same key replays the stored answer and writes nothing", j.replay)
	t.Run("a domain refusal over Postgres is a typed problem and writes nothing", j.overlap)
	t.Run("a stale expectedVersion is refused and a reschedule moves the visit", j.reschedule)
	t.Run("the options see the booking", j.optionsAfter)
	t.Run("run returns nil within a bound once the context is cancelled", j.shutdown)
}

func (j *journey) probes(t *testing.T) {
	for _, path := range []string{"/healthz", "/readyz", "/metrics"} {
		if got := j.srv.status(t, path); got != http.StatusOK {
			t.Errorf("GET %s = %d, want 200", path, got)
		}
	}
}

func (j *journey) card(t *testing.T) {
	resp, err := http.Get(j.srv.base + "/.well-known/agent-card.json")
	if err != nil {
		t.Fatal(err)
	}
	defer func() { _ = resp.Body.Close() }()
	raw, _ := io.ReadAll(resp.Body)
	var card a2a.AgentCard
	if err := json.Unmarshal(raw, &card); err != nil || resp.StatusCode != http.StatusOK {
		t.Fatalf("card = %d %v %s", resp.StatusCode, err, raw)
	}
	if len(card.SupportedInterfaces) != 1 || card.SupportedInterfaces[0].URL != configuredAgentURL {
		t.Errorf("interfaces = %+v, want the configured A2A_AGENT_URL", card.SupportedInterfaces)
	}
	levels := map[string]string{}
	for _, s := range card.Skills {
		for _, tag := range s.Tags {
			if level, ok := strings.CutPrefix(tag, "authority:"); ok {
				levels[s.ID] = level
			}
		}
	}
	if len(levels) != 2 || levels["appointment_options"] != "L1" || levels["book_or_reschedule_appointment"] != "L3" {
		t.Errorf("skills and levels = %v, want appointment_options L1 and book_or_reschedule_appointment L3", levels)
	}
}

func (j *journey) bothPaths(t *testing.T) {
	body := `{"jsonrpc":"2.0","id":1,"method":"SendMessage","params":{"message":{"messageId":"m1","role":"ROLE_USER","parts":[{"data":{"skill":"nope","arguments":{}}}]}}}`
	for _, path := range []string{"/", "/a2a"} {
		req, _ := http.NewRequest(http.MethodPost, j.srv.base+path, strings.NewReader(body))
		req.Header.Set("Content-Type", "application/json")
		req.Header.Set("A2A-Version", string(a2a.Version))
		resp, err := http.DefaultClient.Do(req)
		if err != nil {
			t.Fatalf("POST %s: %v", path, err)
		}
		raw, _ := io.ReadAll(resp.Body)
		_ = resp.Body.Close()
		if resp.StatusCode != http.StatusOK || !strings.Contains(string(raw), "unknown-skill") {
			t.Errorf("POST %s = %d %s, want the in-band unknown-skill problem", path, resp.StatusCode, raw)
		}
	}
}

func (j *journey) options(t *testing.T) {
	out := j.call(t, "appointment_options", map[string]any{
		"siteId": "WH1", "direction": "INBOUND", "doorCodes": []string{door},
		"windowStart": j.start.Format(time.RFC3339), "windowEnd": j.end.Format(time.RFC3339),
	})
	o := out.Data.Options
	if out.Problem != nil || o == nil || len(o.Doors) != 1 || !o.Doors[0].Found || len(o.Doors[0].FreeWindows) != 1 {
		t.Fatalf("options = %+v / %+v, want the whole window free on the one door", out.Problem, o)
	}
	if n := count(t, j.databaseURL, `SELECT count(*) FROM dock_appointments`); n != 0 {
		t.Errorf("dock_appointments rows after a read = %d, want 0", n)
	}
	if n := count(t, j.databaseURL, `SELECT count(*) FROM outbox`); n != 0 {
		t.Errorf("outbox rows after a read = %d, want 0", n)
	}
}

func (j *journey) book(t *testing.T) {
	out := j.call(t, "book_or_reschedule_appointment", j.bookArgs("it-book-1", nil))
	c := out.Data.Change
	if out.Problem != nil || c == nil {
		t.Fatalf("book = %+v", out.Problem)
	}
	j.apptID = c.Appointment.AppointmentID
	if !strings.HasPrefix(j.apptID, "appt-") || c.Appointment.State != "BOOKED" || c.Appointment.SiteID != "WH1" || c.Appointment.Version != 1 || c.Operation != "book" {
		t.Fatalf("unexpected appointment: %+v", c)
	}
	by := c.InitiatedBy
	if by.Via != "a2a" || by.ProposalID != "prop-1" || by.ApprovedBy != "planner-7" || by.AgentID != "carrier-agent" || c.Replayed {
		t.Errorf("initiatedBy = %+v replayed = %v, want via a2a and the three labels, not replayed", by, c.Replayed)
	}
	j.assertBookedRows(t)
}

// assertBookedRows checks what one booking left in Postgres: the aggregate, the
// queued outbox row and the idempotency key, and nothing on Kafka.
func (j *journey) assertBookedRows(t *testing.T) {
	t.Helper()
	if n := count(t, j.databaseURL, `SELECT count(*) FROM dock_appointments WHERE appointment_id = $1 AND state = 'BOOKED' AND version = 1 AND door_code = $2 AND site_id = 'WH1'`, j.apptID, door); n != 1 {
		t.Errorf("dock_appointments rows = %d, want 1", n)
	}
	// The same transactional outbox as REST and MCP; the relay is not in this binary.
	if n := count(t, j.databaseURL, `SELECT count(*) FROM outbox WHERE aggreg_id = $1 AND payload->>'event' = 'DockAppointmentBooked'`, j.apptID); n != 1 {
		t.Errorf("DockAppointmentBooked outbox rows (still queued: the relay is not in this binary) = %d, want 1", n)
	}
	// ADR 0016: the fact carries the attribution the answer echoes (via a2a).
	if n := count(t, j.databaseURL, `SELECT count(*) FROM outbox WHERE aggreg_id = $1 AND payload->>'event' = 'DockAppointmentBooked' AND payload->'data'->'initiated_by'->>'via' = 'a2a' AND payload->'data'->'initiated_by'->>'agent_id' = 'carrier-agent'`, j.apptID); n != 1 {
		t.Errorf("DockAppointmentBooked outbox rows stamped initiated_by via a2a = %d, want 1", n)
	}
	if n := count(t, j.databaseURL, `SELECT count(*) FROM idempotency_keys WHERE key = 'mcp:it-book-1' AND status = 200`); n != 1 {
		t.Errorf("idempotency_keys rows for mcp:it-book-1 = %d, want 1 (the shared agent namespace)", n)
	}
	if n := kafkatest.EndOffset(t, outboundkafka.TopicEvents); n != 0 {
		t.Errorf("the events topic holds %d messages, want 0 (cmd/a2a publishes nothing itself)", n)
	}
}

func (j *journey) replay(t *testing.T) {
	out := j.call(t, "book_or_reschedule_appointment", j.bookArgs("it-book-1", nil))
	c := out.Data.Change
	if c == nil || !c.Replayed || c.Appointment.AppointmentID != j.apptID {
		t.Fatalf("replay = %+v / %+v, want the stored answer for %s", out.Problem, c, j.apptID)
	}
	if n := count(t, j.databaseURL, `SELECT count(*) FROM dock_appointments`); n != 1 {
		t.Errorf("dock_appointments rows after the replay = %d, want 1", n)
	}
	if n := count(t, j.databaseURL, `SELECT count(*) FROM outbox WHERE aggreg_id = $1`, j.apptID); n != 1 {
		t.Errorf("outbox rows after the replay = %d, want 1", n)
	}
	reused := j.call(t, "book_or_reschedule_appointment", j.bookArgs("it-book-1", map[string]any{"carrier": "Other Freight"}))
	if reused.Problem == nil || reused.Problem.Status != 409 || !strings.HasSuffix(reused.Problem.Type, "/idempotency-key-reused") {
		t.Errorf("the same key with other arguments = %+v, want 409 idempotency-key-reused", reused.Problem)
	}
}

func (j *journey) overlap(t *testing.T) {
	out := j.call(t, "book_or_reschedule_appointment", j.bookArgs("it-book-overlap", map[string]any{"asnNumbers": []string{asn2}}))
	if out.Problem == nil || out.Problem.Status != 409 || !strings.HasSuffix(out.Problem.Type, "/door-double-booked") {
		t.Fatalf("overlap = %+v, want 409 door-double-booked", out.Problem)
	}
	if n := count(t, j.databaseURL, `SELECT count(*) FROM dock_appointments`); n != 1 {
		t.Errorf("dock_appointments rows after the refused overlap = %d, want 1", n)
	}
	// RETRYABLE refusals are not stored: the key stays free.
	if n := count(t, j.databaseURL, `SELECT count(*) FROM idempotency_keys WHERE key = 'mcp:it-book-overlap'`); n != 0 {
		t.Errorf("a retryable refusal stored its key (%d rows)", n)
	}
}

func (j *journey) reschedule(t *testing.T) {
	later := j.start.Add(4 * time.Hour)
	args := map[string]any{
		"operation": "reschedule", "appointmentId": j.apptID, "windowStart": later.Format(time.RFC3339), "windowEnd": later.Add(2 * time.Hour).Format(time.RFC3339),
		"idempotencyKey": "it-resched-stale", "expectedVersion": 9, "agentId": "carrier-agent",
	}
	stale := j.call(t, "book_or_reschedule_appointment", args)
	if stale.Problem == nil || stale.Problem.Status != 412 || !strings.HasSuffix(stale.Problem.Type, "/precondition-failed") {
		t.Fatalf("stale version = %+v, want 412 precondition-failed", stale.Problem)
	}
	args["idempotencyKey"], args["expectedVersion"] = "it-resched-1", 1
	moved := j.call(t, "book_or_reschedule_appointment", args)
	c := moved.Data.Change
	if moved.Problem != nil || c == nil || c.Appointment.Version != 2 || !c.Appointment.WindowStart.Equal(later) || c.InitiatedBy.Via != "a2a" {
		t.Fatalf("reschedule = %+v / %+v", moved.Problem, c)
	}
	if n := count(t, j.databaseURL, `SELECT count(*) FROM outbox WHERE aggreg_id = $1 AND payload->>'event' = 'DockAppointmentRescheduled' AND payload->'data'->'initiated_by'->>'via' = 'a2a'`, j.apptID); n != 1 {
		t.Errorf("DockAppointmentRescheduled outbox rows stamped initiated_by via a2a = %d, want 1", n)
	}
}

func (j *journey) optionsAfter(t *testing.T) {
	out := j.call(t, "appointment_options", map[string]any{
		"siteId": "WH1", "direction": "INBOUND", "windowStart": j.start.Format(time.RFC3339), "windowEnd": j.start.Add(8 * time.Hour).Format(time.RFC3339),
	})
	o := out.Data.Options
	if out.Problem != nil || o == nil || len(o.Doors) != 1 || o.Doors[0].DoorCode != door || len(o.Doors[0].FreeWindows) != 2 {
		t.Fatalf("options after the booking = %+v / %+v, want the door found through its appointment with the visit carved out", out.Problem, o)
	}
}

func (j *journey) shutdown(t *testing.T) {
	j.srv.stop()
	select {
	case err := <-j.srv.done:
		if err != nil {
			t.Errorf("runWith = %v, want nil on a clean stop", err)
		}
	case <-time.After(60 * time.Second):
		t.Fatal("runWith did not return within 60s")
	}
	j.srv.done <- nil // the cleanup waits for one more value
	if got := j.srv.status(t, "/healthz"); got != 0 {
		t.Errorf("GET /healthz after the stop = %d, want a refused connection", got)
	}
}
