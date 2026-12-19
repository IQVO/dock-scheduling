package usecases_test

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"reflect"
	"sort"
	"testing"
	"time"

	"pgregory.net/rapid"

	"github.com/claudioed/dock-scheduling/internal/adapters/outbound/kafka"
	"github.com/claudioed/dock-scheduling/internal/adapters/outbound/memory"
	"github.com/claudioed/dock-scheduling/internal/application/outbox"
	"github.com/claudioed/dock-scheduling/internal/application/ports"
	"github.com/claudioed/dock-scheduling/internal/application/repository"
	"github.com/claudioed/dock-scheduling/internal/application/usecases"
	"github.com/claudioed/dock-scheduling/internal/application/views"
	"github.com/claudioed/dock-scheduling/internal/domain/dockappointment"
	"github.com/claudioed/dock-scheduling/internal/domain/shared"
)

// svcAppt is the model of one stored appointment.
type svcAppt struct {
	state      dockappointment.State
	version    int64
	door, site string
	direction  string
	start, end time.Time
	asn        string
}

// svcStored is what the model says an idempotency key holds: the fingerprint and either
// the booked appointment id or the stored refusal.
type svcStored struct {
	fp, id, refusal string
}

type svcEvent struct {
	name, id string
	version  int64
}

// Door facts of the fixture: the site and dock flow of each door; D-NOPE is not a door.
var (
	svcDoorSite = map[string]string{"D-IN": "WH1", "D-OUT": "WH1", "D-BOTH": "WH1", "D-BOTH2": "WH1", "D-OTHER": "WH2"}
	svcDoorFlow = map[string]string{"D-IN": "INBOUND", "D-OUT": "OUTBOUND", "D-BOTH": "BOTH", "D-BOTH2": "BOTH", "D-OTHER": "BOTH"}
	svcFlows    = map[string]shared.DockFlow{"INBOUND": shared.FlowInbound, "OUTBOUND": shared.FlowOutbound, "BOTH": shared.FlowBoth}
	// svcIntegration are the appointment facts that go to the integration topic AND its
	// analytics twin (two CloudEvents); every other appointment fact is analytics only.
	svcIntegration = map[string]bool{
		"DockAppointmentBooked": true, "DockAppointmentRescheduled": true, "DockAppointmentCancelled": true, "DockAppointmentNoShow": true,
		"DockAppointmentDoorReassigned": true,
	}
	// svcFinal are the refusals stored under an idempotency key and replayed (the answer
	// cannot change); every other refusal releases the key (it depends on state).
	svcFinal = []error{
		dockappointment.ErrInvalidWindow, dockappointment.ErrWindowInPast, dockappointment.ErrUnknownDoor, dockappointment.ErrDoorFlowMismatch,
		dockappointment.ErrUnknownAsn, dockappointment.ErrMissingOutboundRef,
	}
)

func svcClassify(err error) (string, string, bool) {
	for _, f := range svcFinal {
		if errors.Is(err, f) {
			return "refused", f.Error(), true
		}
	}
	return "", "", false
}

type svcCoverage struct{ actions, states map[string]int }

// svcHarness drives the use case service over the in-memory adapters against a model of
// the stored appointments, the idempotency keys and the published facts.
type svcHarness struct {
	ctx   context.Context
	store *memory.Store
	clock *fakeClock
	ids   *fakeIDs
	svc   *usecases.Service
	idem  usecases.Idempotency
	cov   *svcCoverage

	appts     map[string]*svcAppt
	order     []string
	keys      map[string]svcStored
	requests  map[string]usecases.BookCommand // the request behind each stored fingerprint
	published []svcEvent
}

func newSvcHarness(t *rapid.T, cov *svcCoverage) *svcHarness {
	s := memory.NewStore()
	h := &svcHarness{
		ctx: context.Background(), store: s, clock: &fakeClock{now: t0}, ids: &fakeIDs{}, cov: cov,
		appts: map[string]*svcAppt{}, keys: map[string]svcStored{}, requests: map[string]usecases.BookCommand{},
	}
	h.svc = usecases.New(usecases.Deps{
		Appointments: s.Appointments(), Calendars: s.Calendars(), Carriers: s.Carriers(), Doors: s.Doors(), Asns: s.Asns(), Cutoffs: s.Cutoffs(),
		Plans: s.Plans(), PlanIDs: h.ids, Processed: s, Events: s, Metrics: &memory.Metrics{}, IDs: h.ids, Clock: h.clock, UoW: s,
	})
	h.idem = usecases.Idempotency{Store: s.Idempotency(), UoW: s, Now: func() time.Time { return h.clock.now }}
	steps := []error{
		s.Doors().UpsertZone(h.ctx, "zone-dock", "WH1"), s.Doors().UpsertZone(h.ctx, "zone-dock2", "WH2"),
		s.Asns().Register(h.ctx, "ASN-1", t0), s.Asns().Register(h.ctx, "ASN-2", t0),
		s.Cutoffs().Replace(h.ctx, "WH1", "UTC", []repository.Cutoff{{ID: "WH1-1500"}}),
	}
	for door, site := range svcDoorSite {
		zone := map[string]string{"WH1": "zone-dock", "WH2": "zone-dock2"}[site]
		steps = append(steps, s.Doors().UpsertDoor(h.ctx, door, zone, svcFlows[svcDoorFlow[door]], ""))
	}
	for _, err := range steps {
		if err != nil {
			t.Fatalf("fixture: %v", err)
		}
	}
	return h
}

func (h *svcHarness) hit(a string) { h.cov.actions[a]++ }

func (h *svcHarness) Tick(t *rapid.T) {
	h.hit("tick")
	h.clock.now = h.clock.now.Add(time.Duration(rapid.IntRange(0, 6).Draw(t, "tickQ")) * 5 * time.Minute)
}

// drawWindow draws a window around the clock on the 30 minute grid, sometimes too long,
// empty, off the 15 minute grid or in the past.
func (h *svcHarness) drawWindow(t *rapid.T) (time.Time, time.Time) {
	base := h.clock.now.Truncate(30 * time.Minute)
	start := base.Add(time.Duration(rapid.IntRange(-1, 6).Draw(t, "startQ")) * 30 * time.Minute)
	end := start.Add(time.Duration(rapid.IntRange(0, 9).Draw(t, "lenQ")) * 30 * time.Minute)
	if rapid.IntRange(0, 9).Draw(t, "offGrid") == 0 {
		start = start.Add(5 * time.Minute)
	}
	return start, end
}

func (h *svcHarness) windowErr(start, end time.Time) error {
	switch {
	case !end.After(start) || end.Sub(start) > 4*time.Hour || start.Minute()%15 != 0:
		return dockappointment.ErrInvalidWindow
	case start.Before(h.clock.now):
		return dockappointment.ErrWindowInPast
	}
	return nil
}

func flowAllows(door, direction string) bool {
	return svcDoorFlow[door] == "BOTH" || svcDoorFlow[door] == direction
}

// overlapping says whether another active appointment holds the door in [start, end).
func (h *svcHarness) overlapping(self, door string, start, end time.Time) bool {
	for id, a := range h.appts {
		if id != self && a.door == door && a.state.Active() && a.start.Before(end) && start.Before(a.end) {
			return true
		}
	}
	return false
}

func (h *svcHarness) asnTaken(asn string) bool {
	for _, a := range h.appts {
		if a.asn == asn && a.state.Active() {
			return true
		}
	}
	return false
}

// bookOutcome is the model's answer to a booking: the refusal, in the order the use case
// checks (door, window and references shape, flow, known references, overlap), or nil.
func (h *svcHarness) bookOutcome(cmd usecases.BookCommand) error {
	site, known := svcDoorSite[cmd.DoorCode]
	asn := ""
	if len(cmd.ASNNumbers) > 0 {
		asn = cmd.ASNNumbers[0]
	}
	switch {
	case !known:
		return dockappointment.ErrUnknownDoor
	case h.windowErr(cmd.WindowStart, cmd.WindowEnd) != nil:
		return h.windowErr(cmd.WindowStart, cmd.WindowEnd)
	case !flowAllows(cmd.DoorCode, cmd.Direction):
		return dockappointment.ErrDoorFlowMismatch
	case cmd.Direction == "INBOUND" && asn == "ASN-9":
		return dockappointment.ErrUnknownAsn
	case cmd.Direction == "OUTBOUND" && site != "WH1": // the cutoff is only known at WH1
		return dockappointment.ErrMissingOutboundRef
	case cmd.Direction == "INBOUND" && h.asnTaken(asn):
		return dockappointment.ErrAsnAlreadyScheduled
	case h.overlapping("", cmd.DoorCode, cmd.WindowStart, cmd.WindowEnd):
		return dockappointment.ErrDoorDoubleBooked
	}
	return nil
}

func (h *svcHarness) drawBook(t *rapid.T) usecases.BookCommand {
	start, end := h.drawWindow(t)
	cmd := usecases.BookCommand{
		DoorCode:  rapid.SampledFrom([]string{"D-IN", "D-OUT", "D-BOTH", "D-BOTH", "D-BOTH2", "D-OTHER", "D-NOPE"}).Draw(t, "door"),
		Direction: rapid.SampledFrom([]string{"INBOUND", "INBOUND", "OUTBOUND"}).Draw(t, "direction"),
		Carrier:   "ACME Freight", WindowStart: start, WindowEnd: end,
	}
	if len(h.order) > 0 && rapid.IntRange(0, 2).Draw(t, "over") == 0 { // aim at a booked door window
		o := h.appts[rapid.SampledFrom(h.order).Draw(t, "overID")]
		cmd.DoorCode, cmd.Direction, cmd.WindowStart, cmd.WindowEnd = o.door, o.direction, o.start, o.end
	}
	if cmd.Direction == "INBOUND" {
		cmd.ASNNumbers = []string{rapid.SampledFrom([]string{"ASN-1", "ASN-1", "ASN-2", "ASN-9"}).Draw(t, "asn")}
	} else {
		cmd.CPTID = "WH1-1500"
	}
	return cmd
}

// Book is BookAppointment behind an idempotency key, as an agent write runs it: a new key
// runs the booking; the same key with the same request replays the first answer (the same
// appointment, or the same stored refusal) and publishes nothing; the same key with another
// request is refused; a refusal that depends on state releases the key.
func (h *svcHarness) Book(t *rapid.T) {
	key := rapid.SampledFrom([]string{"k1", "k2", "k3", "k4", "k5", "k6"}).Draw(t, "key")
	cmd := h.drawBook(t)
	if prev, ok := h.keys[key]; ok && rapid.Bool().Draw(t, "replaySame") {
		cmd = h.requests[prev.fp] // the very request the key was first used with
	}
	fp, err := usecases.Fingerprint("book_appointment", cmd)
	if err != nil {
		t.Fatal(err)
	}
	out, err := h.idem.Do(h.ctx, key, fp, func(ctx context.Context) ([]byte, error) {
		v, err := h.svc.BookAppointment(ctx, cmd)
		if err != nil {
			return nil, err
		}
		return json.Marshal(v)
	}, svcClassify)
	if prev, ok := h.keys[key]; ok {
		h.checkReplay(t, key, prev, fp, out, err)
		return
	}
	h.checkFirstBooking(t, key, fp, cmd, out, err)
}

func (h *svcHarness) checkReplay(t *rapid.T, key string, prev svcStored, fp string, out usecases.Outcome, err error) {
	switch {
	case prev.fp != fp:
		h.hit("book-key-reused")
		if !errors.Is(err, usecases.ErrIdempotencyKeyReused) {
			t.Fatalf("key %s with another request: %v, want ErrIdempotencyKeyReused", key, err)
		}
	case prev.refusal != "":
		h.hit("book-replayed-refusal")
		var rf *usecases.ReplayedFailure
		if !errors.As(err, &rf) || rf.Slug != "refused" || rf.Detail != prev.refusal {
			t.Fatalf("key %s: %v, want the stored refusal %q replayed", key, err, prev.refusal)
		}
	default:
		h.hit("book-replayed")
		var v views.AppointmentView
		if err != nil || !out.Replayed || json.Unmarshal(out.Body, &v) != nil || v.AppointmentID != prev.id || v.Version != 1 {
			t.Fatalf("key %s replay: %+v %v, want appointment %s at version 1 replayed", key, v, err, prev.id)
		}
	}
}

func (h *svcHarness) checkFirstBooking(t *rapid.T, key, fp string, cmd usecases.BookCommand, out usecases.Outcome, err error) {
	want := h.bookOutcome(cmd)
	if want != nil {
		if !errors.Is(err, want) {
			t.Fatalf("book %+v at %v: %v, want %v", cmd, h.clock.now, err, want)
		}
		if _, _, final := svcClassify(want); final {
			h.hit("book-refused-final")
			h.keys[key], h.requests[fp] = svcStored{fp: fp, refusal: want.Error()}, cmd
		} else {
			h.hit("book-refused-retryable")
		}
		return
	}
	h.hit("book")
	var v views.AppointmentView
	if err != nil || out.Replayed || json.Unmarshal(out.Body, &v) != nil {
		t.Fatalf("book %+v at %v: %v (%+v)", cmd, h.clock.now, err, out)
	}
	id := v.AppointmentID // the id generator is the service's; the model only asks for a fresh one
	if _, taken := h.appts[id]; taken || id == "" || v.State != "BOOKED" || v.Version != 1 || v.DoorCode != cmd.DoorCode {
		t.Fatalf("booked view %+v, want a fresh id, BOOKED v1 at %s", v, cmd.DoorCode)
	}
	a := &svcAppt{state: dockappointment.Booked, version: 1, door: cmd.DoorCode, site: svcDoorSite[cmd.DoorCode], direction: cmd.Direction, start: cmd.WindowStart, end: cmd.WindowEnd}
	if len(cmd.ASNNumbers) > 0 {
		a.asn = cmd.ASNNumbers[0]
	}
	h.appts[id], h.order = a, append(h.order, id)
	h.keys[key], h.requests[fp] = svcStored{fp: fp, id: id}, cmd
	h.published = append(h.published, svcEvent{"DockAppointmentBooked", id, 1})
}

// drawTarget picks a known appointment, an unknown one, or a malformed id.
func (h *svcHarness) drawTarget(t *rapid.T) string {
	ids := append([]string{apptN(999), "appt-bad"}, h.order...)
	for i := 0; i < 2; i++ {
		ids = append(ids, h.order...)
	}
	return rapid.SampledFrom(ids).Draw(t, "target")
}

func (h *svcHarness) drawExpected(t *rapid.T, id string) int64 {
	v := int64(1)
	if a, ok := h.appts[id]; ok {
		v = a.version
	}
	return rapid.SampledFrom([]int64{0, 0, v, v, v - 1, v + 1}).Draw(t, "expected")
}

// loadErr is the model of loadForCommand: the id shape, existence, the If-Match version.
func (h *svcHarness) loadErr(id string, expected int64) error {
	a, ok := h.appts[id]
	switch {
	case id == "appt-bad":
		return dockappointment.ErrInvalidAppointmentID
	case !ok:
		return ports.ErrNotFound
	case expected != 0 && expected != a.version:
		return usecases.ErrPreconditionFailed
	}
	return nil
}

func (h *svcHarness) rescheduleOutcome(id, door string, expected int64, start, end time.Time) error {
	if err := h.loadErr(id, expected); err != nil {
		return err
	}
	a := h.appts[id]
	target := door
	if target == "" {
		target = a.door
	}
	site, known := svcDoorSite[target]
	switch {
	case !known || site != a.site:
		return dockappointment.ErrUnknownDoor
	case a.state != dockappointment.Booked:
		return dockappointment.ErrIllegalTransition
	case h.windowErr(start, end) != nil:
		return h.windowErr(start, end)
	case !flowAllows(target, a.direction):
		return dockappointment.ErrDoorFlowMismatch
	case h.overlapping(id, target, start, end):
		return dockappointment.ErrDoorDoubleBooked
	}
	return nil
}

func (h *svcHarness) Reschedule(t *rapid.T) {
	id := h.drawTarget(t)
	door := rapid.SampledFrom([]string{"", "", "D-BOTH", "D-BOTH2", "D-IN", "D-OUT", "D-OTHER", "D-NOPE"}).Draw(t, "door")
	expected := h.drawExpected(t, id)
	start, end := h.drawWindow(t)
	want := h.rescheduleOutcome(id, door, expected, start, end)
	v, err := h.svc.RescheduleAppointment(h.ctx, usecases.RescheduleCommand{AppointmentID: id, DoorCode: door, WindowStart: start, WindowEnd: end, ExpectedVersion: expected})
	if want != nil {
		h.hit("reschedule-refused")
		if !errors.Is(err, want) {
			t.Fatalf("reschedule %s to %q %v..%v (expected v%d): %v, want %v", id, door, start, end, expected, err, want)
		}
		return
	}
	h.hit("reschedule")
	a := h.appts[id]
	if door != "" {
		a.door = door
	}
	a.version, a.start, a.end = a.version+1, start, end
	if err != nil || v.Version != a.version || v.DoorCode != a.door || !v.WindowStart.Equal(start) {
		t.Fatalf("reschedule %s: %+v %v, want v%d at %s", id, v, err, a.version, a.door)
	}
	h.published = append(h.published, svcEvent{"DockAppointmentRescheduled", id, a.version})
}

func (h *svcHarness) Cancel(t *rapid.T) {
	id := h.drawTarget(t)
	reason := rapid.SampledFrom([]string{"CARRIER_REQUEST", "SITE_REQUEST", "BORED"}).Draw(t, "reason")
	expected := h.drawExpected(t, id)
	want := h.loadErr(id, expected)
	switch {
	case reason == "BORED":
		want = dockappointment.ErrInvalidReason
	case want == nil && !h.appts[id].state.Active():
		want = dockappointment.ErrIllegalTransition
	}
	v, err := h.svc.CancelAppointment(h.ctx, usecases.CancelCommand{AppointmentID: id, Reason: reason, ExpectedVersion: expected})
	if want != nil {
		h.hit("cancel-refused")
		if !errors.Is(err, want) {
			t.Fatalf("cancel %s (%s, expected v%d): %v, want %v", id, reason, expected, err, want)
		}
		return
	}
	h.hit("cancel")
	a := h.appts[id]
	a.state, a.version = dockappointment.Cancelled, a.version+1
	if err != nil || v.State != "CANCELLED" || v.Version != a.version || v.CancellationReason != reason {
		t.Fatalf("cancel %s: %+v %v", id, v, err)
	}
	h.published = append(h.published, svcEvent{"DockAppointmentCancelled", id, a.version})
}

func (h *svcHarness) ReportEta(t *rapid.T) {
	id := h.drawTarget(t)
	want := h.loadErr(id, 0)
	if want == nil && h.appts[id].state != dockappointment.Booked {
		want = dockappointment.ErrIllegalTransition
	}
	var eta time.Time
	if a, ok := h.appts[id]; ok {
		eta = a.start.Add(time.Duration(rapid.IntRange(-30, 60).Draw(t, "etaOffMin")) * time.Minute)
	} else {
		eta = h.clock.now
	}
	res, err := h.svc.ReportEta(h.ctx, usecases.EtaCommand{AppointmentID: id, EtaAt: eta})
	if want != nil {
		h.hit("eta-refused")
		if !errors.Is(err, want) {
			t.Fatalf("eta %s: %v, want %v", id, err, want)
		}
		return
	}
	a := h.appts[id]
	a.version++
	late := eta.After(a.start.Add(15 * time.Minute)) // the default arrival tolerance
	if err != nil || res.AtRisk != late || res.Appointment.Version != a.version {
		t.Fatalf("eta %s at %v (window %v): %+v %v, want at risk %v v%d", id, eta, a.start, res, err, late, a.version)
	}
	if late {
		h.hit("eta-late")
		h.published = append(h.published, svcEvent{"DockAppointmentAtRisk", id, a.version})
		return
	}
	h.hit("eta-on-time")
}

// check is the invariant: every stored appointment reads as the model; the published
// domain facts, their wire rendering and their CloudEvents (type, subject, how many) are
// exactly the ones the model predicts, in order.
func (h *svcHarness) check(t *rapid.T) {
	for _, id := range h.order {
		m := h.appts[id]
		h.cov.states[string(m.state)]++
		v, err := h.svc.GetAppointment(h.ctx, id)
		if err != nil || v.State != string(m.state) || v.Version != m.version || v.DoorCode != m.door || !v.WindowStart.Equal(m.start) || !v.WindowEnd.Equal(m.end) {
			t.Fatalf("appointment %s reads %+v %v, model %+v", id, v, err, *m)
		}
	}
	var got []svcEvent
	for _, e := range h.store.Published() {
		ev, ok := e.(dockappointment.Event)
		if !ok {
			t.Fatalf("published a %T, the model publishes appointment facts only", e)
		}
		got = append(got, svcEvent{ev.EventName(), ev.AppointmentID(), ev.AppointmentVersion()})
	}
	if !reflect.DeepEqual(got, h.published) && (len(got) != 0 || len(h.published) != 0) {
		t.Fatalf("published facts\ngot  %v\nwant %v", got, h.published)
	}
	h.checkWire(t)
}

func (h *svcHarness) checkWire(t *rapid.T) {
	wire := h.store.PublishedWire()
	if len(wire) != len(h.published) {
		t.Fatalf("%d wire facts for %d published facts", len(wire), len(h.published))
	}
	for i, w := range wire {
		want := h.published[i]
		msgs, err := kafka.Encode(outbox.Fact{EventID: fmt.Sprintf("evt-%d", i), Entity: "dockappointment", Event: w.Event, AggregateID: want.id, OccurredAt: t0, Data: w.Data})
		count := 1
		if svcIntegration[want.name] {
			count = 2
		}
		if err != nil || w.Event != want.name || len(msgs) != count {
			t.Fatalf("fact %d %s: %d CloudEvents %v, want %s as %d", i, w.Event, len(msgs), err, want.name, count)
		}
		for _, m := range msgs {
			var ce struct{ SpecVersion, Type, Subject string }
			if json.Unmarshal(m.Value, &ce) != nil || ce.SpecVersion != "1.0" || ce.Type != "com.warehouse.wms.dock-scheduling.dockappointment."+want.name || ce.Subject != want.id {
				t.Fatalf("fact %d CloudEvent %s, want type ...dockappointment.%s subject %s", i, m.Value, want.name, want.id)
			}
		}
	}
}

func runServiceModel(t *testing.T, cov *svcCoverage) {
	rapid.Check(t, func(t *rapid.T) {
		h := newSvcHarness(t, cov)
		t.Repeat(map[string]func(*rapid.T){
			"Book": h.Book, "Book2": h.Book, "Reschedule": h.Reschedule, "Reschedule2": h.Reschedule, "Cancel": h.Cancel, "ReportEta": h.ReportEta, "Tick": h.Tick, "": h.check,
		})
	})
}

// TestServiceModelProp drives the use case service over the in-memory adapters with
// random bookings (behind idempotency keys, as an agent write runs them), reschedules,
// cancellations and ETA reports, legal and illegal, and checks each answer against a model
// of the stored appointments: the refusal and its order (errors.Is), the returned view,
// the idempotency key (a replay returns the same appointment or the same stored refusal and
// publishes nothing; another request under the key is refused; a state-dependent refusal
// frees the key), and the published facts with their CloudEvents type, subject and count.
func TestServiceModelProp(t *testing.T) {
	runServiceModel(t, &svcCoverage{actions: map[string]int{}, states: map[string]int{}})
}

// TestServiceModelPropCoverage: the generators run every outcome, replays included, and
// reach a cancelled appointment.
func TestServiceModelPropCoverage(t *testing.T) {
	cov := &svcCoverage{actions: map[string]int{}, states: map[string]int{}}
	runServiceModel(t, cov)
	var missing []string
	for _, a := range []string{
		"book", "book-refused-final", "book-refused-retryable", "book-replayed", "book-replayed-refusal", "book-key-reused",
		"reschedule", "reschedule-refused", "cancel", "cancel-refused", "eta-late", "eta-on-time", "eta-refused", "tick",
	} {
		if cov.actions[a] == 0 {
			missing = append(missing, a)
		}
	}
	sort.Strings(missing)
	if len(missing) > 0 || cov.states["CANCELLED"] == 0 {
		t.Fatalf("never ran %v / states %v (actions %v)", missing, cov.states, cov.actions)
	}
}
