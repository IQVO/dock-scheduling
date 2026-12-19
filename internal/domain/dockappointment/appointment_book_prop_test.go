package dockappointment_test

import (
	"errors"
	"reflect"
	"time"

	"pgregory.net/rapid"

	da "github.com/claudioed/dock-scheduling/internal/domain/dockappointment"
	"github.com/claudioed/dock-scheduling/internal/domain/shared"
)

// bookRefs is one drawn set of references with the outcome the documented rules give for
// it, written out by hand (INBOUND: one or more distinct non-blank ASNs and nothing else;
// OUTBOUND: a cpt id or a shipment, and no ASN).
type bookRefs struct {
	direction string
	asns      []string
	cpt       string
	shipments []string
	want      error
}

var propBookRefs = []bookRefs{
	{"INBOUND", []string{"ASN-1"}, "", nil, nil},
	{"INBOUND", []string{"ASN-1", "ASN-2"}, "", nil, nil},
	{"INBOUND", nil, "", nil, da.ErrUnknownAsn},
	{"INBOUND", []string{"  "}, "", nil, da.ErrUnknownAsn},
	{"INBOUND", []string{"ASN-1", "ASN-1"}, "", nil, da.ErrDuplicateAsn},
	{"INBOUND", []string{"ASN-1"}, "CPT-1", nil, da.ErrInvalidRefs},
	{"INBOUND", []string{"ASN-1"}, "", []string{"SHP-1"}, da.ErrInvalidRefs},
	{"OUTBOUND", nil, "CPT-1", nil, nil},
	{"OUTBOUND", nil, "", []string{"SHP-1", "SHP-2"}, nil},
	{"OUTBOUND", nil, "CPT-1", []string{"SHP-1"}, nil},
	{"OUTBOUND", nil, "", nil, da.ErrMissingOutboundRef},
	{"OUTBOUND", []string{"ASN-1"}, "CPT-1", nil, da.ErrInvalidRefs},
	{"OUTBOUND", nil, " ", nil, da.ErrInvalidRefs},
	{"OUTBOUND", nil, "", []string{"SHP\x01"}, da.ErrInvalidRefs},
	{"SIDEWAYS", []string{"ASN-1"}, "", nil, shared.ErrInvalidDirection},
}

// book is Book (the creation command) with legal and illegal parameters at the model's
// clock: a refusal returns no aggregate and no event; an accepted booking is BOOKED at
// version 1 and raises exactly DockAppointmentBooked with the booking's data. It never
// touches the appointment under test.
func (m *apptModel) book(t *rapid.T) {
	now := m.tick(t)
	refs := rapid.SampledFrom(propBookRefs).Draw(t, "refs")
	start := now.Add(time.Duration(rapid.IntRange(-2, 16).Draw(t, "bookStartQ")) * 15 * time.Minute)
	end := start.Add(time.Duration(rapid.IntRange(-1, 18).Draw(t, "bookLenQ")) * 15 * time.Minute)
	if rapid.IntRange(0, 5).Draw(t, "offGrid") == 0 {
		end = end.Add(time.Minute)
	}
	seal := rapid.SampledFrom([]string{"", "SEAL-9", "bad\x02seal"}).Draw(t, "seal")
	want := m.bookWant(refs, start, end, seal, now)
	before := m.a.Snapshot()
	a, evs, err := da.Book(da.BookParams{
		ID: propOtherID, SiteID: "WH1", DoorCode: "D-02", Direction: refs.direction, Carrier: "ACME", CarrierSCAC: "ACMF",
		WindowStart: start, WindowEnd: end, ASNNumbers: refs.asns, CPTID: refs.cpt, ShipmentRefs: refs.shipments, ExpectedSeal: seal,
		Rules: m.rules, Now: now,
	})
	if !reflect.DeepEqual(before, m.a.Snapshot()) {
		t.Fatal("booking another appointment changed the appointment under test")
	}
	if want != nil {
		m.hit("book-refused")
		if !errors.Is(err, want) || a != nil || len(evs) != 0 {
			t.Fatalf("book %+v %v..%v seal %q: %v (%v, %d events), want %v", refs, start, end, seal, err, a, len(evs), want)
		}
		return
	}
	m.hit("book")
	if err != nil || a == nil || len(evs) != 1 {
		t.Fatalf("book %+v %v..%v: %v %v", refs, start, end, evs, err)
	}
	checkNewBooking(t, a, evs[0], seal, now)
	m.checkBooked(t, evs[0], "D-02", start, end, refs.asns, refs.cpt, refs.shipments)
}

// checkNewBooking: a new appointment is BOOKED at version 1, created and updated now, and
// its one event carries version 1 and now.
func checkNewBooking(t *rapid.T, a *da.DockAppointment, ev da.Event, seal string, now time.Time) {
	if a.State() != da.Booked || a.Version() != 1 || !a.CreatedAt().Equal(now) || !a.UpdatedAt().Equal(now) || a.ExpectedSeal() != seal {
		t.Fatalf("new booking %+v, want BOOKED v1 created at %v", a.Snapshot(), now)
	}
	if ev.AppointmentVersion() != 1 || !ev.OccurredAt().Equal(now) {
		t.Fatalf("booked event %+v, want version 1 at %v", ev, now)
	}
}

// bookWant is the model's refusal of a booking, in the documented order: direction, window
// shape, references, seal, then a window that starts before now.
func (m *apptModel) bookWant(refs bookRefs, start, end time.Time, seal string, now time.Time) error {
	switch {
	case refs.direction == "SIDEWAYS":
		return refs.want
	case m.windowErr(start, end) != nil:
		return da.ErrInvalidWindow
	case refs.want != nil:
		return refs.want
	case seal == "bad\x02seal":
		return da.ErrInvalidRefs
	case start.Before(now):
		return da.ErrWindowInPast
	}
	return nil
}

// checkBooked asserts the payload of a DockAppointmentBooked event.
func (m *apptModel) checkBooked(t *rapid.T, ev da.Event, door string, start, end time.Time, asns []string, cpt string, shipments []string) {
	e, ok := ev.(da.BookedEvent)
	if !ok || e.EventName() != "DockAppointmentBooked" || e.DoorCode != door || !e.WindowStart.Equal(start) || !e.WindowEnd.Equal(end) {
		t.Fatalf("booked event %+v, want door %s %v..%v", ev, door, start, end)
	}
	if e.Carrier != "ACME" || e.CarrierSCAC != "ACMF" || e.ToleranceMinutes != int(m.rules.ArrivalTolerance/time.Minute) || e.Provenance != da.Native || e.Site != "WH1" {
		t.Fatalf("booked event %+v, want carrier ACME/ACMF, the site tolerance, native, WH1", ev)
	}
	if e.CPTID != cpt || !sameRefs(e.ASNNumbers, asns) || !sameRefs(e.ShipmentRefs, shipments) {
		t.Fatalf("booked event refs %v %q %v, want %v %q %v in booking order", e.ASNNumbers, e.CPTID, e.ShipmentRefs, asns, cpt, shipments)
	}
}

// sameRefs compares two reference lists element by element (nil and empty are the same).
func sameRefs(got, want []string) bool {
	if len(got) != len(want) {
		return false
	}
	for i := range want {
		if got[i] != want[i] {
			return false
		}
	}
	return true
}
