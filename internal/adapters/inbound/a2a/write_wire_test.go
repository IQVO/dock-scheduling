package a2a_test

import (
	"strings"
	"testing"

	"github.com/a2aproject/a2a-go/v2/a2a"

	"github.com/claudioed/dock-scheduling/internal/application/usecases"
)

func TestBookWritesWithAttribution(t *testing.T) {
	h := newHarness(t)
	env, text := h.wire.skill(t, skillWrite, bookArgs("book-1", map[string]any{"proposalId": "prop-7", "approvedBy": "planner-1", "agentId": "carrier-agent"}))
	c := env.Data.Change
	if env.Problem != nil || c == nil || env.Skill != skillWrite || c.Operation != "book" {
		t.Fatalf("envelope = %+v", env)
	}
	assertBookedAppointment(t, c)
	if c.Replayed {
		t.Error("a first call must not be a replay")
	}
	got := c.InitiatedBy
	if got.Via != "a2a" || got.ProposalID != "prop-7" || got.ApprovedBy != "planner-1" || got.AgentID != "carrier-agent" {
		t.Errorf("initiatedBy echo = %+v", got)
	}
	if !strings.HasPrefix(text, "booked "+apptN(1)+" on D-IN 2030-01-07T08:00:00Z..2030-01-07T09:00:00Z (BOOKED, version 1)") {
		t.Errorf("summary = %q", text)
	}
	assertOneInitiator(t, h, "prop-7", "planner-1", "carrier-agent")
	if names := h.eventNames(); len(names) != 1 || names[0] != "DockAppointmentBooked" {
		t.Errorf("events = %v: the booking must leave through the outbox like REST and MCP", names)
	}
}

func assertBookedAppointment(t *testing.T, c *wireChange) {
	t.Helper()
	a := c.Appointment
	if a.AppointmentID != apptN(1) || a.State != "BOOKED" || a.DoorCode != "D-IN" || a.SiteID != "WH1" || a.Version != 1 || !a.WindowStart.Equal(at8) {
		t.Fatalf("appointment = %+v", a)
	}
}

// assertOneInitiator checks that the one write ran under an a2a initiator with
// these labels: what the outbox publisher reads back from the use case context
// to stamp `initiated_by` on the events of the unit of work.
func assertOneInitiator(t *testing.T, h *harness, proposal, approver, agent string) {
	t.Helper()
	if len(h.svc.initiators) != 1 {
		t.Fatalf("initiators = %v", h.svc.initiators)
	}
	in := h.svc.initiators[0]
	if in.Via() != usecases.ViaA2A || in.ProposalID() != proposal || in.ApprovedBy() != approver || in.AgentID() != agent {
		t.Errorf("initiator in the use case context = via %q proposal %q approver %q agent %q", in.Via(), in.ProposalID(), in.ApprovedBy(), in.AgentID())
	}
}

func TestWriteWithoutLabelsStillRecordsTheSurface(t *testing.T) {
	h := newHarness(t)
	env, _ := h.wire.skill(t, skillWrite, bookArgs("book-1", nil))
	if got := env.Data.Change.InitiatedBy; got.Via != "a2a" || got.AgentID != "" {
		t.Fatalf("initiatedBy = %+v, want via a2a and no labels", got)
	}
	if in := h.svc.initiators[0]; in.IsZero() || in.Via() != usecases.ViaA2A {
		t.Fatalf("initiator = %+v: the adapter must always stamp the surface", in)
	}
}

// A caller cannot claim another surface: via is not an argument at all.
func TestCallerCannotSetTheSurface(t *testing.T) {
	h := newHarness(t)
	env, _ := h.wire.skill(t, skillWrite, bookArgs("book-1", map[string]any{"via": "mcp"}))
	wantProblem(t, env, 400, "invalid-argument")
	env, _ = h.wire.skill(t, skillWrite, bookArgs("book-1", map[string]any{"initiatedBy": map[string]any{"via": "rest"}}))
	wantProblem(t, env, 400, "invalid-argument")
	if len(h.svc.initiators) != 0 {
		t.Fatal("a refused request must not reach the use case")
	}
}

func TestBookReplaysTheSameKey(t *testing.T) {
	h := newHarness(t)
	first, _ := h.wire.skill(t, skillWrite, bookArgs("k-1", map[string]any{"agentId": "a1"}))
	// Same key, same arguments (other labels do not matter): the stored answer.
	second, text := h.wire.skill(t, skillWrite, bookArgs("k-1", map[string]any{"agentId": "a2"}))
	f, s := first.Data.Change, second.Data.Change
	if f == nil || s == nil || f.Replayed || !s.Replayed {
		t.Fatalf("replayed first=%+v second=%+v", f, s)
	}
	if s.Appointment.AppointmentID != f.Appointment.AppointmentID || s.InitiatedBy.AgentID != "a1" {
		t.Fatalf("replay = %+v, want the first answer with its original attribution", s)
	}
	if !strings.Contains(text, "replayed") {
		t.Errorf("summary = %q, want the replay said", text)
	}
	if len(h.svc.initiators) != 1 || len(h.eventNames()) != 1 {
		t.Fatalf("the replay wrote again: initiators=%d events=%v", len(h.svc.initiators), h.eventNames())
	}
}

func TestSameKeyWithOtherArgumentsIsRefused(t *testing.T) {
	h := newHarness(t)
	h.wire.skill(t, skillWrite, bookArgs("k-1", nil))
	env, _ := h.wire.skill(t, skillWrite, bookArgs("k-1", map[string]any{"windowStart": rfc(at10), "windowEnd": rfc(at11)}))
	wantProblem(t, env, 409, "idempotency-key-reused")
	// Another operation with the same key is another request too.
	env, _ = h.wire.skill(t, skillWrite, rescheduleArgs("k-1", apptN(1), nil))
	wantProblem(t, env, 409, "idempotency-key-reused")
	if len(h.eventNames()) != 1 {
		t.Fatalf("a refused call wrote: %v", h.eventNames())
	}
}

func TestKeyIsMandatoryAndShaped(t *testing.T) {
	h := newHarness(t)
	env, _ := h.wire.skill(t, skillWrite, bookArgs("", nil))
	wantProblem(t, env, 400, "idempotency-key-required")
	env, _ = h.wire.skill(t, skillWrite, bookArgs(strings.Repeat("k", 129), nil))
	wantProblem(t, env, 400, "idempotency-key-invalid")
	env, _ = h.wire.skill(t, skillWrite, bookArgs("bad\tkey", nil))
	wantProblem(t, env, 400, "idempotency-key-invalid")
	if len(h.svc.initiators) != 0 {
		t.Fatal("a write without a valid key must not reach the use case")
	}
}

func TestOverlongLabelIsAnInvalidInitiator(t *testing.T) {
	h := newHarness(t)
	env, _ := h.wire.skill(t, skillWrite, bookArgs("k-1", map[string]any{"agentId": strings.Repeat("a", 129)}))
	wantProblem(t, env, 422, "invalid-initiator")
}

// A RETRYABLE refusal (ADR 0014) is answered but not stored: once the door
// frees up the SAME key and arguments book.
func TestRetryableRefusalReleasesTheKey(t *testing.T) {
	h := newHarness(t)
	occupied := h.seedBooking(inboundBooking("D-IN", "ASN-2", at8, at9))
	env, _ := h.wire.skill(t, skillWrite, bookArgs("k-conflict", nil))
	wantProblem(t, env, 409, "door-double-booked")

	// The door frees up (a REST cancel, outside this surface).
	if _, err := h.svc.CancelAppointment(t.Context(), usecases.CancelCommand{AppointmentID: occupied, Reason: "SITE_REQUEST"}); err != nil {
		t.Fatal(err)
	}
	env, _ = h.wire.skill(t, skillWrite, bookArgs("k-conflict", nil))
	if env.Problem != nil || env.Data.Change.Replayed || env.Data.Change.Appointment.State != "BOOKED" {
		t.Fatalf("the retry under the released key = %+v / %+v, want a fresh BOOKED", env.Problem, env.Data.Change)
	}
}

// A FINAL refusal is stored under its key and replayed with the same slug.
func TestFinalRefusalIsStoredAndReplayed(t *testing.T) {
	h := newHarness(t)
	args := map[string]any{"direction": "OUTBOUND", "doorCode": "D-OUT", "asnNumbers": nil}
	env, _ := h.wire.skill(t, skillWrite, bookArgs("k-final", args))
	wantProblem(t, env, 422, "missing-outbound-ref")
	again, _ := h.wire.skill(t, skillWrite, bookArgs("k-final", args))
	wantProblem(t, again, 422, "missing-outbound-ref")
	if again.Problem.Detail != env.Problem.Detail {
		t.Errorf("a replayed refusal keeps its detail: %q vs %q", again.Problem.Detail, env.Problem.Detail)
	}
}

func TestBookRefusalsUseTheRestClassification(t *testing.T) {
	h := newHarness(t)
	for name, tc := range map[string]struct {
		extra  map[string]any
		status int
		slug   string
	}{
		"unknown door":   {map[string]any{"doorCode": "NOPE"}, 422, "unknown-door"},
		"flow mismatch":  {map[string]any{"doorCode": "D-OUT"}, 422, "door-flow-mismatch"},
		"unknown asn":    {map[string]any{"asnNumbers": []string{"ASN-404"}}, 422, "unknown-asn"},
		"duplicate asn":  {map[string]any{"asnNumbers": []string{"ASN-1", "ASN-1"}}, 422, "duplicate-asn"},
		"window in past": {map[string]any{"windowStart": rfc(at8.AddDate(-1, 0, 0)), "windowEnd": rfc(at8.AddDate(-1, 0, 0).Add(1e9 * 3600))}, 422, "window-in-past"},
		"bad direction":  {map[string]any{"direction": "SIDEWAYS"}, 422, "invalid-direction"},
		"bad timestamp":  {map[string]any{"windowStart": "soon"}, 400, "invalid-argument"},
		"no timestamp":   {map[string]any{"windowEnd": ""}, 400, "invalid-argument"},
	} {
		t.Run(name, func(t *testing.T) {
			env, _ := h.wire.skill(t, skillWrite, bookArgs("k-"+strings.ReplaceAll(name, " ", "-"), tc.extra))
			wantProblem(t, env, tc.status, tc.slug)
		})
	}
	if len(h.eventNames()) != 0 {
		t.Fatalf("a refused booking published %v", h.eventNames())
	}
}

func TestBookRefusesASuspendedCarrier(t *testing.T) {
	h := newHarness(t)
	ctx := t.Context()
	if _, err := h.svc.RegisterCarrier(ctx, usecases.RegisterCarrierCommand{SCAC: "ACMF", Name: "ACME Freight"}); err != nil {
		t.Fatal(err)
	}
	if _, err := h.svc.SuspendCarrier(ctx, usecases.SuspendCarrierCommand{SCAC: "ACMF", Reason: "insurance lapsed"}); err != nil {
		t.Fatal(err)
	}
	env, _ := h.wire.skill(t, skillWrite, bookArgs("k-1", nil))
	wantProblem(t, env, 409, "carrier-suspended")
}

func TestRescheduleMovesTheAppointment(t *testing.T) {
	h := newHarness(t)
	id := h.seedBooking(inboundBooking("D-IN", "ASN-2", at8, at9))
	env, text := h.wire.skill(t, skillWrite, rescheduleArgs("r-1", id, map[string]any{"approvedBy": "planner-1", "expectedVersion": 1}))
	c := env.Data.Change
	if env.Problem != nil || c == nil || c.Operation != "reschedule" {
		t.Fatalf("envelope = %+v / %+v", env.Problem, c)
	}
	if c.Appointment.AppointmentID != id || !c.Appointment.WindowStart.Equal(at10) || c.Appointment.Version != 2 || c.Appointment.DoorCode != "D-IN" {
		t.Fatalf("appointment = %+v, want moved to 10:00 on the same door at version 2", c.Appointment)
	}
	if c.InitiatedBy.Via != "a2a" || c.InitiatedBy.ApprovedBy != "planner-1" {
		t.Errorf("initiatedBy = %+v", c.InitiatedBy)
	}
	if !strings.HasPrefix(text, "rescheduled "+id) {
		t.Errorf("summary = %q", text)
	}
	if got := h.svc.initiators; len(got) != 1 || got[0].Via() != usecases.ViaA2A {
		t.Errorf("the reschedule must run under an a2a initiator, got %v", got)
	}
	if names := h.eventNames(); len(names) != 2 || names[1] != "DockAppointmentRescheduled" {
		t.Errorf("events = %v", names)
	}
}

func TestRescheduleCanChangeTheDoorAndReplays(t *testing.T) {
	h := newHarness(t)
	id := h.seedBooking(inboundBooking("D-IN", "ASN-2", at8, at9))
	args := rescheduleArgs("r-1", id, map[string]any{"doorCode": "D-BOTH"})
	first, _ := h.wire.skill(t, skillWrite, args)
	second, _ := h.wire.skill(t, skillWrite, args)
	if first.Data.Change.Appointment.DoorCode != "D-BOTH" || !second.Data.Change.Replayed || len(h.eventNames()) != 2 {
		t.Fatalf("door change / replay = %+v / %+v / events %v", first.Data.Change, second.Data.Change, h.eventNames())
	}
}

func TestRescheduleRefusalsUseTheRestClassification(t *testing.T) {
	h := newHarness(t)
	id := h.seedBooking(inboundBooking("D-IN", "ASN-2", at8, at9))
	for name, tc := range map[string]struct {
		args   map[string]any
		status int
		slug   string
	}{
		"stale version":       {rescheduleArgs("r-1", id, map[string]any{"expectedVersion": 7}), 412, "precondition-failed"},
		"unknown appointment": {rescheduleArgs("r-2", apptN(99), nil), 404, "appointment-not-found"},
		"malformed id":        {rescheduleArgs("r-3", "nope", nil), 400, "invalid-appointment-id"},
		"no id":               {rescheduleArgs("r-4", "", nil), 400, "invalid-argument"},
		"negative version":    {rescheduleArgs("r-5", id, map[string]any{"expectedVersion": -1}), 400, "invalid-argument"},
		"unknown door":        {rescheduleArgs("r-6", id, map[string]any{"doorCode": "NOPE"}), 422, "unknown-door"},
	} {
		t.Run(name, func(t *testing.T) {
			env, _ := h.wire.skill(t, skillWrite, tc.args)
			wantProblem(t, env, tc.status, tc.slug)
		})
	}
}

func TestOperationIsRequiredAndExact(t *testing.T) {
	h := newHarness(t)
	for _, op := range []any{nil, "", "cancel", "BOOK", "report_eta"} {
		args := bookArgs("k-1", map[string]any{"operation": op})
		if op == nil {
			delete(args, "operation")
		}
		env, _ := h.wire.skill(t, skillWrite, args)
		wantProblem(t, env, 400, "invalid-argument")
	}
	if len(h.svc.initiators) != 0 {
		t.Fatal("a request without a known operation must not reach a use case")
	}
}

// Arguments of the other operation are refused, not ignored: a reschedule that
// also names a carrier, a book that names an appointment.
func TestArgumentsOfTheOtherOperationAreRefused(t *testing.T) {
	h := newHarness(t)
	id := h.seedBooking(inboundBooking("D-IN", "ASN-2", at8, at9))
	env, _ := h.wire.skill(t, skillWrite, bookArgs("k-1", map[string]any{"appointmentId": id}))
	wantProblem(t, env, 400, "invalid-argument")
	env, _ = h.wire.skill(t, skillWrite, rescheduleArgs("k-2", id, map[string]any{"carrier": "OTHER"}))
	wantProblem(t, env, 400, "invalid-argument")
	if !strings.Contains(env.Problem.Detail, "carrier") || !strings.Contains(env.Problem.Detail, "reschedule") {
		t.Errorf("detail = %q, want the operation and the name", env.Problem.Detail)
	}
	if len(h.svc.initiators) != 0 {
		t.Fatal("a refused request must not reach the use case")
	}
}

// An infrastructure failure is answered as a generic 500: no DSN, no SQL, and
// the key is not stored, so the same call can run again.
func TestInfrastructureFailureIsAGeneric500AndNotStored(t *testing.T) {
	h := newHarness(t)
	h.svc.failWith = errBoom
	env, _ := h.wire.skill(t, skillWrite, bookArgs("k-1", nil))
	wantProblem(t, env, 500, "internal-error")
	for _, seen := range h.wire.seen {
		if strings.Contains(seen, "password") || strings.Contains(seen, "pq:") {
			t.Fatalf("infrastructure text leaked into an answer: %q", seen)
		}
	}
	h.svc.failWith = nil
	env, _ = h.wire.skill(t, skillWrite, bookArgs("k-1", nil))
	if env.Problem != nil || env.Data.Change.Replayed {
		t.Fatalf("the same key must run the work again after an untyped failure, got %+v / %+v", env.Problem, env.Data.Change)
	}
}

// The surface is exactly the two skills: every other MCP tool name, and the
// writes this agent does not offer, are unknown skills answered in-band.
func TestOtherWritesAreUnknownSkills(t *testing.T) {
	h := newHarness(t)
	for _, name := range []string{"cancel_appointment", "report_eta", "book_appointment", "reschedule_appointment", "register_carrier", "suspend_carrier", "list_appointments"} {
		env, _ := h.wire.skill(t, name, map[string]any{})
		wantProblem(t, env, 400, "unknown-skill")
	}
}

func TestMalformedRequestsAreAnsweredNotRaised(t *testing.T) {
	h := newHarness(t)
	for name, part := range map[string]*a2a.Part{
		"text that is not JSON":    a2a.NewTextPart("book me a dock please"),
		"data without a skill":     a2a.NewDataPart(map[string]any{"arguments": map[string]any{}}),
		"unknown top-level field":  a2a.NewDataPart(map[string]any{"skill": skillOptions, "arguments": optionsArgs(nil), "extra": 1}),
		"raw bytes are not a part": a2a.NewRawPart([]byte("x")),
	} {
		t.Run(name, func(t *testing.T) {
			env, _ := h.wire.call(t, part)
			wantProblem(t, env, 400, "malformed-skill-request")
		})
	}
}

func TestTextPartHoldingTheSkillJSONIsAccepted(t *testing.T) {
	h := newHarness(t)
	env, _ := h.wire.call(t, a2a.NewTextPart(`{"skill":"appointment_options","arguments":{"siteId":"WH1","direction":"INBOUND","windowStart":"2030-01-07T08:00:00Z","windowEnd":"2030-01-07T12:00:00Z","doorCodes":["D-IN"]}}`))
	if env.Problem != nil || env.Data.Options == nil || len(env.Data.Options.Doors) != 1 {
		t.Fatalf("envelope = %+v / %+v", env.Problem, env.Data)
	}
}

// Walk the whole booking story the way a carrier agent would: options, then
// the book of one returned free window, then the options again.
func TestOptionsThenBookThenOptions(t *testing.T) {
	h := newHarness(t)
	opts, _ := h.wire.skill(t, skillOptions, optionsArgs(map[string]any{"doorCodes": []string{"D-IN"}}))
	free := opts.Data.Options.Doors[0].FreeWindows[0]
	book, _ := h.wire.skill(t, skillWrite, bookArgs("story-1", map[string]any{"windowStart": rfc(free.Start), "windowEnd": rfc(free.Start.Add(2 * 3600e9))}))
	if book.Problem != nil || book.Data.Change.Appointment.State != "BOOKED" {
		t.Fatalf("book = %+v / %+v", book.Problem, book.Data.Change)
	}
	after, _ := h.wire.skill(t, skillOptions, optionsArgs(map[string]any{"doorCodes": []string{"D-IN"}}))
	if free := after.Data.Options.Doors[0].FreeWindows; len(free) != 1 || !free[0].Start.Equal(at10) {
		t.Fatalf("free windows after the booking = %+v, want only 10:00-12:00 left", free)
	}
	// Discovery now finds the door through its appointment.
	disc, _ := h.wire.skill(t, skillOptions, optionsArgs(nil))
	if len(disc.Data.Options.Doors) != 1 || disc.Data.Options.Doors[0].DoorCode != "D-IN" {
		t.Fatalf("discovered doors = %+v", disc.Data.Options.Doors)
	}
}

// No answer or card text teaches a name the strict decoder would then refuse.
func TestAnswersNeverTeachADeprecatedOrForeignName(t *testing.T) {
	h := newHarness(t)
	h.wire.skill(t, skillOptions, optionsArgs(map[string]any{"direction": "SIDEWAYS"}))
	h.wire.skill(t, skillWrite, bookArgs("k-1", map[string]any{"carrier": ""}))
	h.wire.skill(t, skillWrite, rescheduleArgs("k-2", apptN(9), nil))
	for _, seen := range h.wire.seen {
		for _, name := range []string{"buildingId", "siteCode", "site_id", "door_code", "window_start", "Idempotency-Key"} {
			if strings.Contains(seen, name) {
				t.Errorf("an answer mentions %q: %s", name, seen)
			}
		}
	}
}
