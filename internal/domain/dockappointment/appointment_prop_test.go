package dockappointment_test

import (
	"errors"
	"reflect"
	"testing"
	"time"

	"pgregory.net/rapid"

	da "github.com/claudioed/dock-scheduling/internal/domain/dockappointment"
	"github.com/claudioed/dock-scheduling/internal/domain/shared"
)

var propBase = time.Date(2026, 11, 5, 8, 0, 0, 0, time.UTC)

const (
	propApptID  = "appt-123e4567-e89b-12d3-a456-426614174000"
	propOtherID = "appt-123e4567-e89b-12d3-a456-426614174001"
)

// apptModel is the oracle of one DockAppointment: the state, version, door, window and risk
// flag the documented lifecycle says it must hold after every accepted command. A refused
// command must leave the aggregate untouched and raise no event.
type apptModel struct {
	a     *da.DockAppointment
	rules da.Rules
	clock time.Time // the caller's "now", only ever moves forward

	state   da.State
	version int64
	door    string
	start   time.Time
	end     time.Time
	atRisk  da.AtRiskCause
	hasEta  bool
	reason  da.Reason

	cov *apptCoverage
}

// apptCoverage counts the command outcomes and the states a run reached (Hughes: test
// your generators); TestDockAppointmentLifecyclePropCoverage asserts every one was hit.
type apptCoverage struct{ actions, states map[string]int }

func newApptCoverage() *apptCoverage {
	return &apptCoverage{actions: map[string]int{}, states: map[string]int{}}
}

func (m *apptModel) hit(outcome string) { m.cov.actions[outcome]++ }

func (m *apptModel) tick(t *rapid.T) time.Time {
	m.clock = m.clock.Add(time.Duration(rapid.IntRange(0, 8).Draw(t, "tickQ")) * 15 * time.Minute)
	return m.clock
}

func (m *apptModel) active() bool { return m.state == da.Booked || m.state == da.CheckedIn }

// refused asserts that a refused command changed nothing and raised nothing.
func (m *apptModel) refused(t *rapid.T, what string, before da.Snapshot, evs []da.Event, err, want error) {
	m.hit(what + "-refused")
	if !errors.Is(err, want) {
		t.Fatalf("%s: got %v, want %v (state %s)", what, err, want, m.state)
	}
	if len(evs) != 0 {
		t.Fatalf("%s: refused command raised %d events", what, len(evs))
	}
	if !reflect.DeepEqual(before, m.a.Snapshot()) {
		t.Fatalf("%s: refused command changed the aggregate\nbefore %+v\nafter  %+v", what, before, m.a.Snapshot())
	}
}

// accepted asserts one event stamped with the new version and bumps the model version.
func (m *apptModel) accepted(t *rapid.T, what string, evs []da.Event, err error, wantEvents int) {
	m.hit(what)
	if err != nil {
		t.Fatalf("%s: unexpected refusal %v (state %s)", what, err, m.state)
	}
	if len(evs) != wantEvents {
		t.Fatalf("%s: %d events, want %d", what, len(evs), wantEvents)
	}
	m.version++
	for _, e := range evs {
		if e.AppointmentVersion() != m.version || e.AppointmentID() != string(m.a.ID()) || !e.OccurredAt().Equal(m.clock) {
			t.Fatalf("%s: event %s carries version %d id %s at %v, want %d at %v", what, e.EventName(), e.AppointmentVersion(), e.AppointmentID(), e.OccurredAt(), m.version, m.clock)
		}
		if h := headerOf(e); h.Site != "WH1" || h.Flow != shared.Inbound {
			t.Fatalf("%s: event %s header %+v, want site WH1 flow INBOUND", what, e.EventName(), h)
		}
	}
}

// headerOf returns the embedded header of any appointment event.
func headerOf(e da.Event) da.Header {
	switch v := e.(type) {
	case da.BookedEvent:
		return v.Header
	case da.RescheduledEvent:
		return v.Header
	case da.CancelledEvent:
		return v.Header
	case da.NoShowEvent:
		return v.Header
	case da.CheckedInEvent:
		return v.Header
	case da.DoorReassigned:
		return v.Header
	case da.CompletedEvent:
		return v.Header
	case da.AtRisk:
		return v.Header
	}
	return da.Header{}
}

func (m *apptModel) windowErr(start, end time.Time) error {
	g := m.rules.Granularity
	if !end.After(start) || end.Sub(start) > m.rules.MaxWindow {
		return da.ErrInvalidWindow
	}
	if start.Unix()%int64(g/time.Second) != 0 || end.Unix()%int64(g/time.Second) != 0 {
		return da.ErrInvalidWindow
	}
	return nil
}

func (m *apptModel) reschedule(t *rapid.T) {
	now := m.tick(t)
	door := rapid.SampledFrom([]string{"", "D-01", "D-02", "bad door", "a/b"}).Draw(t, "door")
	start := now.Add(time.Duration(rapid.IntRange(-2, 40).Draw(t, "startQ")) * 15 * time.Minute)
	end := start.Add(time.Duration(rapid.IntRange(-1, 20).Draw(t, "lenQ")) * 15 * time.Minute)
	before := m.a.Snapshot()
	evs, err := m.a.Reschedule(door, start, end, m.rules, now)
	switch {
	case m.state != da.Booked:
		m.refused(t, "reschedule", before, evs, err, da.ErrIllegalTransition)
	case door == "bad door" || door == "a/b":
		m.refused(t, "reschedule", before, evs, err, shared.ErrInvalidDoorCode)
	case m.windowErr(start, end) != nil:
		m.refused(t, "reschedule", before, evs, err, da.ErrInvalidWindow)
	case start.Before(now):
		m.refused(t, "reschedule", before, evs, err, da.ErrWindowInPast)
	default:
		m.accepted(t, "reschedule", evs, err, 1)
		prevDoor, prevStart, prevEnd := m.door, m.start, m.end
		if door != "" {
			m.door = door
		}
		m.start, m.end, m.atRisk, m.hasEta = start, end, "", false
		m.checkRescheduled(t, evs[0], prevDoor, prevStart, prevEnd)
	}
}

func (m *apptModel) checkRescheduled(t *rapid.T, ev da.Event, prevDoor string, prevStart, prevEnd time.Time) {
	e, ok := ev.(da.RescheduledEvent)
	if !ok || e.DoorCode != m.door || e.PreviousDoorCode != prevDoor || !e.WindowStart.Equal(m.start) || !e.WindowEnd.Equal(m.end) {
		t.Fatalf("reschedule event %+v, want door %s<-%s window %v..%v", ev, m.door, prevDoor, m.start, m.end)
	}
	if !e.PreviousWindowStart.Equal(prevStart) || !e.PreviousWindowEnd.Equal(prevEnd) || e.ToleranceMinutes != int(m.rules.ArrivalTolerance/time.Minute) {
		t.Fatalf("reschedule event %+v, want previous window %v..%v and the site tolerance", ev, prevStart, prevEnd)
	}
	if m.a.DoorOverride() {
		t.Fatal("a rescheduled appointment is a checked booking again, not a door override")
	}
}

func (m *apptModel) cancel(t *rapid.T) {
	now := m.tick(t)
	reason := rapid.SampledFrom([]da.Reason{da.CarrierRequest, da.SiteRequest, da.AsnCancelled, da.TurnedAway, da.DoorRetired, "", "BORED"}).Draw(t, "reason")
	before := m.a.Snapshot()
	evs, err := m.a.Cancel(reason, now)
	switch {
	case reason == "" || reason == "BORED":
		m.refused(t, "cancel", before, evs, err, da.ErrInvalidReason)
	case !m.active():
		m.refused(t, "cancel", before, evs, err, da.ErrIllegalTransition)
	default:
		m.accepted(t, "cancel", evs, err, 1)
		m.state, m.reason, m.atRisk = da.Cancelled, reason, ""
		if e, ok := evs[0].(da.CancelledEvent); !ok || e.Reason != reason || e.DoorCode != m.door {
			t.Fatalf("cancel event %+v, want reason %s door %s", evs[0], reason, m.door)
		}
	}
}

func (m *apptModel) reportEta(t *rapid.T) {
	now := m.tick(t)
	eta := m.start.Add(time.Duration(rapid.IntRange(-120, 120).Draw(t, "etaOffMin")) * time.Minute)
	source := rapid.SampledFrom([]string{"telematics", "driver call", "", "   ", string(make([]byte, 65))}).Draw(t, "source")
	if rapid.Bool().Draw(t, "zeroEta") {
		eta = time.Time{}
	}
	before := m.a.Snapshot()
	evs, err := m.a.ReportEta(eta, source, m.rules, now)
	switch {
	case m.state != da.Booked:
		m.refused(t, "reportEta", before, evs, err, da.ErrIllegalTransition)
	case etaInvalid(eta, source):
		m.refused(t, "reportEta", before, evs, err, da.ErrInvalidEta)
	case eta.After(m.start.Add(m.rules.ArrivalTolerance)):
		m.accepted(t, "reportEta-late", evs, err, 1)
		m.atRisk, m.hasEta = da.LateEta, true
		m.checkLateEta(t, evs[0], eta)
	default:
		m.accepted(t, "reportEta-on-time", evs, err, 0)
		if m.atRisk == da.LateEta {
			m.atRisk = ""
		}
		m.hasEta = true
	}
	if err == nil {
		m.checkEta(t, eta, source, now)
	}
}

// etaInvalid is the documented ETA rule: set, with a non-blank source of at most 64 characters.
func etaInvalid(eta time.Time, source string) bool {
	return eta.IsZero() || source == "" || source == "   " || len(source) > 64
}

func (m *apptModel) checkLateEta(t *rapid.T, ev da.Event, eta time.Time) {
	e, ok := ev.(da.AtRisk)
	if !ok || e.Cause != da.LateEta || !e.EtaAt.Equal(eta) || !e.WindowStart.Equal(m.start) || !e.WindowEnd.Equal(m.end) || e.DoorCode != m.door {
		t.Fatalf("late eta event %+v, want LATE_ETA at %v for %v..%v door %s", ev, eta, m.start, m.end, m.door)
	}
}

// checkEta asserts the stored ETA is the accepted report.
func (m *apptModel) checkEta(t *rapid.T, eta time.Time, source string, now time.Time) {
	if got := m.a.Eta(); got == nil || !got.At.Equal(eta) || got.Source != source || !got.ReportedAt.Equal(now) {
		t.Fatalf("eta %+v, want %v from %q reported at %v", got, eta, source, now)
	}
}

func (m *apptModel) markAtRisk(t *rapid.T) {
	now := m.tick(t)
	cause := rapid.SampledFrom([]da.AtRiskCause{da.LateEta, da.DoorReassignedOverlap}).Draw(t, "cause")
	before := m.a.Snapshot()
	evs, err := m.a.MarkAtRisk(cause, now)
	if m.state != da.Booked {
		m.refused(t, "markAtRisk", before, evs, err, da.ErrIllegalTransition)
		return
	}
	m.accepted(t, "markAtRisk", evs, err, 1)
	m.atRisk = cause
	if e, ok := evs[0].(da.AtRisk); !ok || e.Cause != cause || !e.EtaAt.IsZero() || e.DoorCode != m.door {
		t.Fatalf("at-risk event %+v, want cause %s and no eta", evs[0], cause)
	}
}

func (m *apptModel) recordArrival(t *rapid.T) {
	now := m.tick(t)
	at := m.start.Add(time.Duration(rapid.IntRange(-90, 90).Draw(t, "arrOffMin")) * time.Minute)
	before := m.a.Snapshot()
	evs, err := m.a.RecordArrival(at, "visit-1", m.rules, now)
	if m.state != da.Booked {
		m.refused(t, "recordArrival", before, evs, err, da.ErrIllegalTransition)
		return
	}
	m.accepted(t, "recordArrival", evs, err, 1)
	m.state, m.atRisk = da.CheckedIn, ""
	want := da.OnTime
	if at.Before(m.start.Add(-m.rules.ArrivalTolerance)) {
		want = da.Early
	} else if at.After(m.start.Add(m.rules.ArrivalTolerance)) {
		want = da.Late
	}
	if got := m.a.Arrival(); got == nil || got.Status != want || got.Implicit || !got.At.Equal(at) || got.VisitID != "visit-1" {
		t.Fatalf("arrival at %v (window start %v, tolerance %v): %+v, want status %s", at, m.start, m.rules.ArrivalTolerance, got, want)
	}
	if e, ok := evs[0].(da.CheckedInEvent); !ok || e.ArrivalStatus != want || !e.CheckedInAt.Equal(at) || e.VisitID != "visit-1" || e.DoorCode != m.door {
		t.Fatalf("checked-in event %+v, want %s at %v door %s", evs[0], want, at, m.door)
	}
}

func (m *apptModel) reassignDoor(t *rapid.T) {
	now := m.tick(t)
	door := rapid.SampledFrom([]string{"D-01", "D-02", "D-03", "bad door"}).Draw(t, "door")
	before := m.a.Snapshot()
	evs, err := m.a.ReassignDoor(door, now)
	switch {
	case !m.active():
		m.refused(t, "reassignDoor", before, evs, err, da.ErrIllegalTransition)
	case door == "bad door":
		m.refused(t, "reassignDoor", before, evs, err, shared.ErrInvalidDoorCode)
	case door == m.door:
		m.hit("reassignDoor-same")
		if err != nil || len(evs) != 0 || !reflect.DeepEqual(before, m.a.Snapshot()) {
			t.Fatalf("reassign to the same door must be a silent no-op: %v %v", evs, err)
		}
	default:
		m.accepted(t, "reassignDoor", evs, err, 1)
		if e, ok := evs[0].(da.DoorReassigned); !ok || e.FromDoorCode != m.door || e.ToDoorCode != door {
			t.Fatalf("door reassigned event %+v, want %s -> %s", evs[0], m.door, door)
		}
		m.door = door
		if !m.a.DoorOverride() {
			t.Fatal("a reassigned door must be flagged as an override")
		}
	}
}

func (m *apptModel) recordDoorRelease(t *rapid.T) {
	now := m.tick(t)
	at := now.Add(-time.Duration(rapid.IntRange(0, 30).Draw(t, "agoMin")) * time.Minute)
	before := m.a.Snapshot()
	evs, err := m.a.RecordDoorRelease(at, now)
	if !m.active() {
		m.refused(t, "recordDoorRelease", before, evs, err, da.ErrIllegalTransition)
		return
	}
	m.accepted(t, "recordDoorRelease", evs, err, 1)
	implicit := m.state == da.Booked
	m.state, m.atRisk = da.Completed, ""
	if arr := m.a.Arrival(); arr == nil || arr.Implicit != implicit {
		t.Fatalf("release from a booked appointment must record an implicit arrival (and only then): %+v", arr)
	}
	if !m.a.CompletedAt().Equal(at) {
		t.Fatalf("completed at %v, want %v", m.a.CompletedAt(), at)
	}
	if e, ok := evs[0].(da.CompletedEvent); !ok || !e.CompletedAt.Equal(at) || e.DoorCode != m.door {
		t.Fatalf("completed event %+v, want completed at %v door %s", evs[0], at, m.door)
	}
	if implicit {
		m.hit("recordDoorRelease-implicit")
	}
}

func (m *apptModel) markNoShow(t *rapid.T) {
	now := m.tick(t)
	before := m.a.Snapshot()
	evs, err := m.a.MarkNoShow(m.rules, now)
	switch {
	case m.state != da.Booked:
		m.refused(t, "markNoShow", before, evs, err, da.ErrIllegalTransition)
	case now.Before(m.end.Add(m.rules.NoShowGrace)):
		m.refused(t, "markNoShow", before, evs, err, da.ErrNoShowTooEarly)
	default:
		m.accepted(t, "markNoShow", evs, err, 1)
		m.state, m.atRisk = da.NoShow, ""
		if e, ok := evs[0].(da.NoShowEvent); !ok || e.DoorCode != m.door || e.Direction != shared.Inbound || e.CarrierSCAC != "ACMF" || !e.WindowEnd.Equal(m.end) {
			t.Fatalf("no-show event %+v, want door %s INBOUND ACMF window end %v", evs[0], m.door, m.end)
		}
		if !m.a.NoShowDueAt(m.rules).Equal(m.end.Add(m.rules.NoShowGrace)) {
			t.Fatalf("NoShowDueAt %v, want %v", m.a.NoShowDueAt(m.rules), m.end.Add(m.rules.NoShowGrace))
		}
	}
}

func (m *apptModel) check(t *rapid.T) {
	a := m.a
	m.cov.states[string(m.state)]++
	if m.atRisk != "" {
		m.cov.states["AT_RISK:"+string(m.atRisk)]++
	}
	if a.State() != m.state || a.Version() != m.version || string(a.DoorCode()) != m.door ||
		!a.Window().Start().Equal(m.start) || !a.Window().End().Equal(m.end) || a.AtRisk() != m.atRisk || a.CancellationReason() != m.reason {
		t.Fatalf("aggregate %+v diverged from model %+v", a.Snapshot(), *m)
	}
	if (a.Eta() != nil) != m.hasEta {
		t.Fatalf("eta %+v, model has eta %v", a.Eta(), m.hasEta)
	}
	if a.AtRisk() != "" && a.State() != da.Booked {
		t.Fatalf("an appointment in %s must not be at risk (%s)", a.State(), a.AtRisk())
	}
	if !a.Window().End().After(a.Window().Start()) {
		t.Fatalf("window %v..%v does not end after it starts", a.Window().Start(), a.Window().End())
	}
	if a.State().Terminal() == a.State().Active() {
		t.Fatalf("state %s is both or neither terminal and active", a.State())
	}
	m.checkRoundTrip(t)
}

// checkRoundTrip: a persisted row of any reachable state restores to the same aggregate.
func (m *apptModel) checkRoundTrip(t *rapid.T) {
	a := m.a
	// A persisted row of any reachable state restores to the same aggregate.
	snap := a.Snapshot()
	back, err := da.Restore(snap)
	if err != nil {
		t.Fatalf("Restore(Snapshot()) of a reachable state %s: %v", a.State(), err)
	}
	if !reflect.DeepEqual(snap, back.Snapshot()) {
		t.Fatalf("snapshot round trip changed the aggregate\nbefore %+v\nafter  %+v", snap, back.Snapshot())
	}
}

// TestDockAppointmentLifecycleProp drives one appointment with a long random run of commands and checks
// every outcome against the model: legal transitions only, one event per accepted change
// (its name, header and payload as the model predicts), refused commands change nothing,
// the version starts at 1 and moves by exactly one per accepted change, terminal states
// never move, arrival status and no-show timing follow the site rules, and every reachable
// state survives Snapshot and Restore. Book itself is driven with legal and illegal
// parameters by the book action.
func TestDockAppointmentLifecycleProp(t *testing.T) { runApptModel(t, newApptCoverage()) }

// TestDockAppointmentLifecyclePropCoverage: the generators run every command outcome
// (accepted and each refusal) and reach every non-initial state and both at-risk causes.
func TestDockAppointmentLifecyclePropCoverage(t *testing.T) {
	cov := newApptCoverage()
	runApptModel(t, cov)
	for _, a := range []string{
		"book", "book-refused", "reschedule", "reschedule-refused", "cancel", "cancel-refused", "reportEta-late", "reportEta-on-time",
		"reportEta-refused", "markAtRisk", "markAtRisk-refused", "recordArrival", "recordArrival-refused", "reassignDoor",
		"reassignDoor-same", "reassignDoor-refused", "recordDoorRelease", "recordDoorRelease-implicit", "recordDoorRelease-refused",
		"markNoShow", "markNoShow-refused",
	} {
		if cov.actions[a] == 0 {
			t.Errorf("command outcome %q never ran", a)
		}
	}
	for _, s := range []string{"CHECKED_IN", "CANCELLED", "COMPLETED", "NO_SHOW", "AT_RISK:LATE_ETA", "AT_RISK:DOOR_REASSIGNED_OVERLAP"} {
		if cov.states[s] == 0 {
			t.Errorf("state %s never reached: %v", s, cov.states)
		}
	}
}

func runApptModel(t *testing.T, cov *apptCoverage) {
	rapid.Check(t, func(t *rapid.T) {
		rules := da.Rules{
			MaxWindow:        time.Duration(rapid.IntRange(1, 16).Draw(t, "maxQ")) * 15 * time.Minute,
			Granularity:      15 * time.Minute,
			ArrivalTolerance: time.Duration(rapid.IntRange(0, 6).Draw(t, "tolQ")) * 5 * time.Minute,
			NoShowGrace:      time.Duration(rapid.IntRange(0, 8).Draw(t, "graceQ")) * 15 * time.Minute,
		}
		start := propBase.Add(time.Duration(rapid.IntRange(0, 16).Draw(t, "startQ")) * 15 * time.Minute)
		end := start.Add(time.Duration(rapid.IntRange(1, int(rules.MaxWindow/(15*time.Minute))).Draw(t, "lenQ")) * 15 * time.Minute)
		a, evs, err := da.Book(da.BookParams{
			ID: propApptID, SiteID: "WH1", DoorCode: "D-01", Direction: "INBOUND", Carrier: "ACME", CarrierSCAC: "ACMF",
			WindowStart: start, WindowEnd: end, ASNNumbers: []string{"ASN-1"}, Rules: rules, Now: propBase,
		})
		if err != nil || len(evs) != 1 {
			t.Fatalf("book: %v %v", evs, err)
		}
		m := &apptModel{a: a, rules: rules, clock: propBase, state: da.Booked, version: 1, door: "D-01", start: start, end: end, cov: cov}
		m.checkBooked(t, evs[0], "D-01", start, end, []string{"ASN-1"}, "", nil)
		// t.Repeat ends a run after a handful of steps, and most of them hit a terminal state;
		// drive a long run instead and weight the commands that keep the appointment BOOKED
		// (3:1) so the interplay of ETA, risk, door and window changes is exercised.
		keepBooked := []func(*rapid.T){m.reschedule, m.reportEta, m.markAtRisk, m.reassignDoor, m.book}
		var actions []func(*rapid.T)
		for i := 0; i < 3; i++ {
			actions = append(actions, keepBooked...)
		}
		actions = append(actions, m.cancel, m.recordArrival, m.recordDoorRelease, m.markNoShow)
		for i, n := 0, rapid.IntRange(5, 80).Draw(t, "steps"); i < n; i++ {
			rapid.SampledFrom(actions).Draw(t, "action")(t)
			m.check(t)
		}
	})
}
