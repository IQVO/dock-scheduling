package a2a_test

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"net/http/httptest"
	"strings"
	"testing"
	"time"

	"github.com/a2aproject/a2a-go/v2/a2a"
	"github.com/a2aproject/a2a-go/v2/a2aclient"

	inbounda2a "github.com/claudioed/dock-scheduling/internal/adapters/inbound/a2a"
	"github.com/claudioed/dock-scheduling/internal/adapters/outbound/memory"
	"github.com/claudioed/dock-scheduling/internal/application/repository"
	"github.com/claudioed/dock-scheduling/internal/application/usecases"
	"github.com/claudioed/dock-scheduling/internal/application/views"
	"github.com/claudioed/dock-scheduling/internal/domain/shared"
)

// The fixture's fixed "now" (a Monday) and the hour marks used as windows.
var (
	t0   = time.Date(2030, 1, 7, 6, 0, 0, 0, time.UTC)
	at8  = time.Date(2030, 1, 7, 8, 0, 0, 0, time.UTC)
	at9  = at8.Add(time.Hour)
	at10 = at8.Add(2 * time.Hour)
	at11 = at8.Add(3 * time.Hour)
	at12 = at8.Add(4 * time.Hour)
)

// problemType is the REST type URI of a slug (the same namespace on A2A).
func problemType(slug string) string {
	return "https://errors.dock-scheduling.warehouse-systems.dev/" + slug
}

func rfc(t time.Time) string { return t.Format(time.RFC3339) }

type fixedClock struct{ now time.Time }

func (c *fixedClock) Now() time.Time { return c.now }

type seqIDs struct{ appt, closure int }

func (f *seqIDs) NewAppointmentID() string {
	f.appt++
	return apptN(f.appt)
}

func (f *seqIDs) NewClosureID() string {
	f.closure++
	return fmt.Sprintf("clo-%08x-e89b-12d3-a456-426614174001", f.closure)
}

func apptN(n int) string { return fmt.Sprintf("appt-%08x-e89b-12d3-a456-426614174000", n) }

// recordingService wraps the real use cases and remembers the initiator each
// write ran under (what the outbox publisher reads back from the context).
type recordingService struct {
	*usecases.Service
	initiators []usecases.Initiator
	failWith   error
}

func (r *recordingService) BookAppointment(ctx context.Context, cmd usecases.BookCommand) (views.AppointmentView, error) {
	r.initiators = append(r.initiators, usecases.InitiatorFrom(ctx))
	if r.failWith != nil {
		return views.AppointmentView{}, r.failWith
	}
	return r.Service.BookAppointment(ctx, cmd)
}

func (r *recordingService) RescheduleAppointment(ctx context.Context, cmd usecases.RescheduleCommand) (views.AppointmentView, error) {
	r.initiators = append(r.initiators, usecases.InitiatorFrom(ctx))
	return r.Service.RescheduleAppointment(ctx, cmd)
}

// harness is the real adapter over the real use cases over the in-memory store,
// exactly as cmd/a2a wires them (minus Postgres; cmd/a2a's integration test runs
// the Postgres shape).
type harness struct {
	t     *testing.T
	store *memory.Store
	svc   *recordingService
	deps  inbounda2a.Deps
	wire  *wire
}

func newHarness(t *testing.T) *harness {
	t.Helper()
	store := memory.NewStore()
	seed(t, store)
	clock := &fixedClock{now: t0}
	svc := &recordingService{Service: usecases.New(usecases.Deps{
		Appointments: store.Appointments(), Calendars: store.Calendars(), Carriers: store.Carriers(), Doors: store.Doors(), Asns: store.Asns(), Cutoffs: store.Cutoffs(),
		Processed: store, Events: store, Metrics: &memory.Metrics{}, IDs: &seqIDs{}, Clock: clock, UoW: store,
	})}
	deps := inbounda2a.Deps{Service: svc, Idempotency: usecases.Idempotency{Store: store.Idempotency(), UoW: store, Now: clock.Now}}
	return &harness{t: t, store: store, svc: svc, deps: deps, wire: newWire(t, deps)}
}

func seed(t *testing.T, store *memory.Store) {
	t.Helper()
	ctx := context.Background()
	for _, err := range []error{
		store.Doors().UpsertZone(ctx, "zone-dock", "WH1"),
		store.Doors().UpsertZone(ctx, "zone-other", "WH2"),
		store.Doors().UpsertDoor(ctx, "D-IN", "zone-dock", shared.FlowInbound, ""),
		store.Doors().UpsertDoor(ctx, "D-OUT", "zone-dock", shared.FlowOutbound, ""),
		store.Doors().UpsertDoor(ctx, "D-BOTH", "zone-dock", shared.FlowBoth, ""),
		store.Doors().UpsertDoor(ctx, "D-W2", "zone-other", shared.FlowInbound, ""),
		store.Asns().Register(ctx, "ASN-1", at8),
		store.Asns().Register(ctx, "ASN-2", at8),
		store.Asns().Register(ctx, "ASN-3", at8),
		store.Cutoffs().Replace(ctx, "WH1", "UTC", []repository.Cutoff{{ID: "WH1-1500"}}),
	} {
		if err != nil {
			t.Fatal(err)
		}
	}
}

// seedBooking books through the use case (as REST would) and returns the id.
func (h *harness) seedBooking(cmd usecases.BookCommand) string {
	h.t.Helper()
	v, err := h.svc.Service.BookAppointment(context.Background(), cmd)
	if err != nil {
		h.t.Fatalf("seed booking: %v", err)
	}
	return v.AppointmentID
}

func (h *harness) eventNames() []string {
	var out []string
	for _, ev := range h.store.Published() {
		if n, ok := ev.(interface{ EventName() string }); ok {
			out = append(out, n.EventName())
		}
	}
	return out
}

// --- the wire: JSON-RPC over HTTP, driven by the SDK's own client ----------

// wireEnvelope is a TEST-LOCAL copy of the answer contract. If the adapter's
// envelope drifts, this suite fails instead of silently following it.
type wireEnvelope struct {
	Skill string `json:"skill"`
	Data  struct {
		Options *wireOptions `json:"appointmentOptions"`
		Change  *wireChange  `json:"appointmentChange"`
	} `json:"data"`
	Problem *wireProblem `json:"problem"`
}

type wireProblem struct {
	Type   string `json:"type"`
	Title  string `json:"title"`
	Detail string `json:"detail"`
	Status int    `json:"status"`
}

type wireSpan struct {
	Start time.Time `json:"start"`
	End   time.Time `json:"end"`
}

type wireOptions struct {
	SiteID       string    `json:"siteId"`
	Direction    string    `json:"direction"`
	WindowStart  time.Time `json:"windowStart"`
	WindowEnd    time.Time `json:"windowEnd"`
	Requirements struct {
		SlotGranularityMinutes  int    `json:"slotGranularityMinutes"`
		MaxWindowMinutes        int    `json:"maxWindowMinutes"`
		ArrivalToleranceMinutes int    `json:"arrivalToleranceMinutes"`
		NoShowGraceMinutes      int    `json:"noShowGraceMinutes"`
		WindowRule              string `json:"windowRule"`
		RequiredReferences      string `json:"requiredReferences"`
		OperatingHours          []struct {
			DoorCode *string `json:"doorCode"`
			Weekday  string  `json:"weekday"`
		} `json:"operatingHours"`
		Closures []struct {
			ClosureID string `json:"closureId"`
			DoorCode  string `json:"doorCode"`
		} `json:"closures"`
	} `json:"requirements"`
	Carrier *struct {
		SCAC             string `json:"scac"`
		Registered       bool   `json:"registered"`
		Status           string `json:"status"`
		MayBook          bool   `json:"mayBook"`
		SuspensionReason string `json:"suspensionReason"`
	} `json:"carrier"`
	DoorsSource string `json:"doorsSource"`
	Doors       []struct {
		DoorCode    string     `json:"doorCode"`
		Found       bool       `json:"found"`
		SiteID      string     `json:"siteId"`
		FreeWindows []wireSpan `json:"freeWindows"`
		Truncated   bool       `json:"truncated"`
		Detail      string     `json:"detail"`
	} `json:"doors"`
	Notes    []string `json:"notes"`
	NextStep string   `json:"nextStep"`
}

type wireChange struct {
	Operation   string `json:"operation"`
	Appointment struct {
		AppointmentID string    `json:"appointmentId"`
		SiteID        string    `json:"siteId"`
		Direction     string    `json:"direction"`
		DoorCode      string    `json:"doorCode"`
		Carrier       string    `json:"carrier"`
		WindowStart   time.Time `json:"windowStart"`
		WindowEnd     time.Time `json:"windowEnd"`
		ASNNumbers    []string  `json:"asnNumbers"`
		State         string    `json:"state"`
		Version       int64     `json:"version"`
	} `json:"appointment"`
	InitiatedBy struct {
		Via        string `json:"via"`
		ProposalID string `json:"proposalId"`
		ApprovedBy string `json:"approvedBy"`
		AgentID    string `json:"agentId"`
	} `json:"initiatedBy"`
	Replayed bool `json:"replayed"`
}

type wire struct {
	client *a2aclient.Client
	// seen collects every text an agent could read (problem title/detail and
	// the reply's text part), for the vocabulary-leak check.
	seen []string
}

func newWire(t *testing.T, deps inbounda2a.Deps) *wire {
	t.Helper()
	srv := httptest.NewServer(inbounda2a.Handler(inbounda2a.NewExecutor(deps)))
	t.Cleanup(srv.Close)
	card := inbounda2a.Card(inbounda2a.Config{AgentURL: srv.URL + "/", Version: "test"})
	client, err := a2aclient.NewFromCard(context.Background(), card)
	if err != nil {
		t.Fatalf("NewFromCard: %v", err)
	}
	return &wire{client: client}
}

// call sends one message part and returns the decoded envelope and the
// one-line text summary of the agent's reply.
func (w *wire) call(t *testing.T, part *a2a.Part) (wireEnvelope, string) {
	t.Helper()
	resp, err := w.client.SendMessage(context.Background(), &a2a.SendMessageRequest{Message: a2a.NewMessage(a2a.MessageRoleUser, part)})
	if err != nil {
		t.Fatalf("SendMessage: %v", err)
	}
	msg, ok := resp.(*a2a.Message)
	if !ok || len(msg.Parts) < 2 {
		t.Fatalf("reply = %T, want a message with a data and a text part", resp)
	}
	data, ok := msg.Parts[0].Content.(a2a.Data)
	if !ok {
		t.Fatalf("first reply part is %T, want data", msg.Parts[0].Content)
	}
	raw, _ := json.Marshal(data.Value)
	var env wireEnvelope
	if err := json.Unmarshal(raw, &env); err != nil {
		t.Fatalf("reply is not the skill envelope: %v (%s)", err, raw)
	}
	text, _ := msg.Parts[1].Content.(a2a.Text)
	w.seen = append(w.seen, string(text), string(raw))
	return env, string(text)
}

func (w *wire) skill(t *testing.T, skill string, args map[string]any) (wireEnvelope, string) {
	t.Helper()
	return w.call(t, a2a.NewDataPart(map[string]any{"skill": skill, "arguments": args}))
}

func wantProblem(t *testing.T, env wireEnvelope, status int, slug string) {
	t.Helper()
	if env.Problem == nil {
		t.Fatalf("expected a %d %s problem, got data: %+v", status, slug, env.Data)
	}
	if env.Problem.Status != status || env.Problem.Type != problemType(slug) {
		t.Fatalf("problem = %+v, want %d %s", env.Problem, status, slug)
	}
}

func merge(base, extra map[string]any) map[string]any {
	out := map[string]any{}
	for k, v := range base {
		out[k] = v
	}
	for k, v := range extra {
		out[k] = v
	}
	return out
}

// bookArgs is a valid inbound booking of ASN-1 on D-IN, 08:00-09:00.
func bookArgs(key string, extra map[string]any) map[string]any {
	return merge(map[string]any{
		"operation": "book", "idempotencyKey": key,
		"direction": "INBOUND", "doorCode": "D-IN", "carrier": "ACME Freight", "carrierScac": "ACMF",
		"windowStart": rfc(at8), "windowEnd": rfc(at9), "asnNumbers": []string{"ASN-1"},
	}, extra)
}

func rescheduleArgs(key, id string, extra map[string]any) map[string]any {
	return merge(map[string]any{
		"operation": "reschedule", "idempotencyKey": key, "appointmentId": id,
		"windowStart": rfc(at10), "windowEnd": rfc(at11),
	}, extra)
}

func optionsArgs(extra map[string]any) map[string]any {
	return merge(map[string]any{"siteId": "WH1", "direction": "INBOUND", "windowStart": rfc(at8), "windowEnd": rfc(at12)}, extra)
}

const (
	skillOptions = "appointment_options"
	skillWrite   = "book_or_reschedule_appointment"
)

var errBoom = errors.New("pq: password authentication failed for user dock")

func contains(haystack []string, needle string) bool {
	for _, h := range haystack {
		if strings.Contains(h, needle) {
			return true
		}
	}
	return false
}
