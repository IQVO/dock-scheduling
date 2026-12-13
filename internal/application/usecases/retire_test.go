package usecases_test

import (
	"context"
	"errors"
	"slices"
	"testing"
	"time"

	"github.com/claudioed/dock-scheduling/internal/application/ports"
	"github.com/claudioed/dock-scheduling/internal/application/usecases"
	"github.com/claudioed/dock-scheduling/internal/application/views"
	"github.com/claudioed/dock-scheduling/internal/domain/carrier"
	"github.com/claudioed/dock-scheduling/internal/domain/dockappointment"
	"github.com/claudioed/dock-scheduling/internal/domain/dockcalendar"
	"github.com/claudioed/dock-scheduling/internal/domain/shared"
)

func (e *env) view(id string) views.AppointmentView {
	e.t.Helper()
	v, err := e.svc.GetAppointment(context.Background(), id)
	if err != nil {
		e.t.Fatal(err)
	}
	return v
}

func TestRetiringADoorMovesItsFutureAppointmentToTheFirstFreeCompatibleDoorOfTheSite(t *testing.T) {
	e := newEnv(t)
	ctx := context.Background()
	busy := e.book(inboundCmd("D-BOTH", at8, at10, "ASN-2"))
	id := e.book(inboundCmd("D-IN", at8, at10, "ASN-1"))
	must(t, e.svc.ConsumeSlotDecommissioned(ctx, e.eventID(), "D-IN"))

	// D-BOTH overlaps, D-BOTH2 is free and takes inbound; D-OUT (outbound only)
	// and D-OTHER (another site) are never candidates.
	v := e.view(id)
	if v.State != "BOOKED" || v.DoorCode != "D-BOTH2" || !v.WindowStart.Equal(at8) || !v.WindowEnd.Equal(at10) || v.Version != 2 {
		t.Fatalf("appointment = %+v, want it BOOKED on D-BOTH2 in the same window at version 2", v)
	}
	if e.view(busy).Version != 1 {
		t.Fatal("the appointment already on D-BOTH must not change")
	}
	if got := e.eventNames(); got[len(got)-1] != "DockAppointmentRescheduled" {
		t.Fatalf("events = %v, want a DockAppointmentRescheduled last", got)
	}
}

func TestRetiringADoorCancelsAFutureAppointmentNoOtherDoorCanTake(t *testing.T) {
	e := newEnv(t)
	ctx := context.Background()
	e.book(inboundCmd("D-BOTH", at8, at10, "ASN-2"))
	e.book(inboundCmd("D-BOTH2", at9, at11, "ASN-3"))
	id := e.book(inboundCmd("D-IN", at8, at10, "ASN-1"))
	must(t, e.svc.ConsumeSlotDecommissioned(ctx, e.eventID(), "D-IN"))

	v := e.view(id)
	if v.State != "CANCELLED" || v.CancellationReason != "DOOR_RETIRED" || v.DoorCode != "D-IN" {
		t.Fatalf("appointment = %+v, want it CANCELLED with DOOR_RETIRED on D-IN", v)
	}
	if got := e.eventNames(); got[len(got)-1] != "DockAppointmentCancelled" {
		t.Fatalf("events = %v, want a DockAppointmentCancelled last", got)
	}
}

func TestRetiringADoorLeavesStartedAndCheckedInAppointmentsAlone(t *testing.T) {
	e := newEnv(t)
	ctx := context.Background()
	started := e.book(inboundCmd("D-IN", at8, at10, "ASN-1"))
	arrived := e.book(inboundCmd("D-IN", at10, at12, "ASN-2"))
	must(t, e.svc.ConsumeVisitCheckedIn(ctx, e.eventID(), "visit-1", "WH1", arrived, at8))
	e.clock.now = at9 // the first window has started, the second truck is at the door
	must(t, e.svc.ConsumeSlotDecommissioned(ctx, e.eventID(), "D-IN"))

	if v := e.view(started); v.State != "BOOKED" || v.DoorCode != "D-IN" || v.Version != 1 {
		t.Fatalf("started appointment = %+v, want it untouched", v)
	}
	if v := e.view(arrived); v.State != "CHECKED_IN" || v.DoorCode != "D-IN" || v.Version != 2 {
		t.Fatalf("checked-in appointment = %+v, want it untouched", v)
	}
}

func TestADockSlotReRegisteredWithAnotherRoleRetiresTheDoorToo(t *testing.T) {
	e := newEnv(t)
	ctx := context.Background()
	id := e.book(outboundCmd("D-OUT", at8, at10))
	must(t, e.svc.ConsumeSlotRegistered(ctx, e.eventID(), "D-OUT", "zone-dock", "Storage", "", ""))

	if v := e.view(id); v.State != "BOOKED" || v.DoorCode != "D-BOTH" {
		t.Fatalf("appointment = %+v, want it moved to D-BOTH", v)
	}
}

func TestARedeliveredDecommissionChangesNothingMore(t *testing.T) {
	e := newEnv(t)
	ctx := context.Background()
	id := e.book(inboundCmd("D-IN", at8, at10, "ASN-1"))
	must(t, e.svc.ConsumeSlotDecommissioned(ctx, "evt-retire", "D-IN"))
	before := len(e.eventNames())
	must(t, e.svc.ConsumeSlotDecommissioned(ctx, "evt-retire", "D-IN"))
	if len(e.eventNames()) != before || e.view(id).Version != 2 {
		t.Fatal("a duplicate CloudEvents id must be a no-op")
	}
}

func TestOnePassMovesABoundedBatchAndTheNextPassTheRest(t *testing.T) {
	e := newEnv(t)
	ctx := context.Background()
	const n = 105 // more than one pass handles
	ids := make([]string, 0, n)
	day := 24 * time.Hour
	for i := range n {
		start := at8.Add(time.Duration(i) * day)
		ids = append(ids, e.book(outboundCmd("D-OUT", start, start.Add(time.Hour))))
	}
	must(t, e.svc.ConsumeSlotDecommissioned(ctx, e.eventID(), "D-OUT"))
	onOut := func() int {
		c := 0
		for _, id := range ids {
			if e.view(id).DoorCode == "D-OUT" {
				c++
			}
		}
		return c
	}
	if got := onOut(); got != n-100 {
		t.Fatalf("%d appointments still on D-OUT after one pass, want %d", got, n-100)
	}
	res, err := e.svc.RunRetiredDoorPass(ctx)
	must(t, err)
	if got := onOut(); got != 0 || res.Count != n-100 || !slices.Contains(res.AppointmentIDs, ids[n-1]) {
		t.Fatalf("after the later pass %d remain, result %+v", got, res)
	}
}

func TestTheNoShowSweepAlsoRehomesWhatIsLeftOnARetiredDoor(t *testing.T) {
	e := newEnv(t)
	ctx := context.Background()
	id := e.book(inboundCmd("D-IN", at8, at10, "ASN-1"))
	must(t, e.store.Doors().RemoveDoor(ctx, "D-IN")) // a retirement this service did not rehome
	res, err := e.svc.RunNoShowSweep(ctx)
	must(t, err)
	if v := e.view(id); v.DoorCode != "D-BOTH" || res.Count != 0 {
		t.Fatalf("appointment = %+v, sweep = %+v: want it moved, and the no-show count unchanged", v, res)
	}
}

func TestAnEarlyDockedTrailerOnADoorUnknownToTheCopyIsLeftAloneByTheSweep(t *testing.T) {
	e := newEnv(t)
	ctx := context.Background()
	id := e.book(inboundCmd("D-IN", at10, at12, "ASN-1"))
	e.clock.now = at8
	must(t, e.svc.ConsumeTrailerDocked(ctx, e.eventID(), "", id, "D-YARD9", at8))
	before := e.view(id)
	_, err := e.svc.RunNoShowSweep(ctx)
	must(t, err)
	if v := e.view(id); v.State != "BOOKED" || v.DoorCode != "D-YARD9" || v.Version != before.Version {
		t.Fatalf("before=%+v after=%+v: the trailer is physically at D-YARD9", before, v)
	}
}

func TestAnEarlyDockedTrailerStaysWhenItsDoorIsRetired(t *testing.T) {
	e := newEnv(t)
	ctx := context.Background()
	id := e.book(inboundCmd("D-IN", at10, at12, "ASN-1"))
	e.clock.now = at8
	must(t, e.svc.ConsumeTrailerDocked(ctx, e.eventID(), "", id, "D-BOTH", at8))
	before := e.view(id)
	must(t, e.svc.ConsumeSlotDecommissioned(ctx, e.eventID(), "D-BOTH"))
	if v := e.view(id); v.State != "BOOKED" || v.DoorCode != "D-BOTH" || v.Version != before.Version {
		t.Fatalf("before=%+v after=%+v: the trailer is physically at D-BOTH", before, v)
	}
}

func TestRetiringADoorSkipsACandidateDoorClosedOverTheWindow(t *testing.T) {
	e := newEnv(t)
	ctx := context.Background()
	id := e.book(inboundCmd("D-IN", at8, at10, "ASN-1"))
	_, err := e.svc.ScheduleDoorClosure(ctx, usecases.ClosureCommand{SiteID: "WH1", DoorCode: "D-BOTH", From: at9, To: at10, Reason: "leveller"})
	must(t, err)
	must(t, e.svc.ConsumeSlotDecommissioned(ctx, e.eventID(), "D-IN"))
	if v := e.view(id); v.State != "BOOKED" || v.DoorCode != "D-BOTH2" {
		t.Fatalf("appointment = %+v, want it on D-BOTH2: D-BOTH is closed 09:00-10:00", v)
	}
}

func TestRetiringADoorMovesASuspendedCarriersAppointment(t *testing.T) {
	e := newEnv(t)
	ctx := context.Background()
	e.registerCarrier("ACMF", "ACME Freight", "1234567", "654321")
	id := e.book(inboundCmd("D-IN", at8, at10, "ASN-1"))
	e.suspend("ACMF") // the suspension keeps the booking; the carrier did nothing
	must(t, e.svc.ConsumeSlotDecommissioned(ctx, e.eventID(), "D-IN"))
	if v := e.view(id); v.State != "BOOKED" || v.DoorCode != "D-BOTH" {
		t.Fatalf("appointment = %+v, want it moved to D-BOTH, not cancelled", v)
	}
	// the carrier rule still holds for a move the carrier asks for
	if _, err := e.svc.RescheduleAppointment(ctx, usecases.RescheduleCommand{AppointmentID: id, DoorCode: "D-BOTH2", WindowStart: at8, WindowEnd: at10}); !errors.Is(err, carrier.ErrCarrierSuspended) {
		t.Fatalf("a requested reschedule of a suspended carrier = %v, want ErrCarrierSuspended", err)
	}
}

// failingDoors fails the door read of one door once armed: an infra error, not a refusal.
type failingDoors struct {
	ports.DoorView
	door  shared.DoorCode
	armed bool
}

var errInfra = errors.New("connection reset")

func (f *failingDoors) Door(ctx context.Context, code shared.DoorCode) (*dockappointment.Door, error) {
	if f.armed && code == f.door {
		return nil, errInfra
	}
	return f.DoorView.Door(ctx, code)
}

func TestAnInfraErrorWhileRehomingAbortsTheWholeRetirement(t *testing.T) {
	fd := &failingDoors{door: "D-BOTH"}
	e := newEnvWith(t, func(d *usecases.Deps) { fd.DoorView = d.Doors; d.Doors = fd })
	ctx := context.Background()
	id := e.book(inboundCmd("D-IN", at8, at10, "ASN-1"))
	events := len(e.eventNames())
	fd.armed = true
	if err := e.svc.ConsumeSlotDecommissioned(ctx, "evt-retire", "D-IN"); !errors.Is(err, errInfra) {
		t.Fatalf("ConsumeSlotDecommissioned = %v, want the infra error", err)
	}
	fd.armed = false
	if d, _ := e.store.Doors().Door(ctx, "D-IN"); d == nil {
		t.Fatal("the door removal must roll back with the failed rehome")
	}
	if v := e.view(id); v.State != "BOOKED" || v.DoorCode != "D-IN" || v.Version != 1 || len(e.eventNames()) != events {
		t.Fatalf("appointment = %+v, events %d -> %d: want nothing changed", v, events, len(e.eventNames()))
	}
	must(t, e.svc.ConsumeSlotDecommissioned(ctx, "evt-retire", "D-IN")) // the redelivery applies it
	if v := e.view(id); v.DoorCode != "D-BOTH" {
		t.Fatalf("after the redelivery = %+v", v)
	}
}

// listedAppointments answers the retired-door listing with a fixed list (a
// listing taken before the appointment or its door changed), or an error.
type listedAppointments struct {
	ports.AppointmentRepo
	ids []string
	err error
}

func (l *listedAppointments) ListBookedOnRetiredDoors(context.Context, time.Time, int) ([]string, error) {
	return l.ids, l.err
}

func TestTheSweepLeavesAListedAppointmentWhoseDoorCameBack(t *testing.T) {
	la := &listedAppointments{}
	e := newEnvWith(t, func(d *usecases.Deps) { la.AppointmentRepo = d.Appointments; d.Appointments = la })
	ctx := context.Background()
	id := e.book(inboundCmd("D-IN", at8, at10, "ASN-1"))
	la.ids = []string{id} // listed while D-IN was gone; facility-layout registered it again since
	res, err := e.svc.RunRetiredDoorPass(ctx)
	must(t, err)
	if v := e.view(id); v.DoorCode != "D-IN" || v.Version != 1 || res.Count != 1 {
		t.Fatalf("appointment = %+v, pass = %+v: want it left on D-IN", v, res)
	}
}

func TestTheSweepLeavesAListedAppointmentWhoseWindowHasStarted(t *testing.T) {
	la := &listedAppointments{}
	e := newEnvWith(t, func(d *usecases.Deps) { la.AppointmentRepo = d.Appointments; d.Appointments = la })
	ctx := context.Background()
	id := e.book(inboundCmd("D-IN", at8, at10, "ASN-1"))
	must(t, e.store.Doors().RemoveDoor(ctx, "D-IN"))
	la.ids = []string{id}
	e.clock.now = at9 // the window started after the listing
	_, err := e.svc.RunRetiredDoorPass(ctx)
	must(t, err)
	if v := e.view(id); v.State != "BOOKED" || v.DoorCode != "D-IN" || v.Version != 1 {
		t.Fatalf("appointment = %+v, want it untouched: the truck may be at D-IN", v)
	}
}

func TestTheSweepReturnsARetiredDoorPassFailureWithTheNoShowResult(t *testing.T) {
	la := &listedAppointments{}
	e := newEnvWith(t, func(d *usecases.Deps) { la.AppointmentRepo = d.Appointments; d.Appointments = la })
	ctx := context.Background()
	id := e.book(inboundCmd("D-BOTH", at8, at10))
	la.err = errInfra
	e.clock.now = at10.Add(time.Hour)
	res, err := e.svc.RunNoShowSweep(ctx)
	if !errors.Is(err, errInfra) || res.Count != 1 || res.AppointmentIDs[0] != id {
		t.Fatalf("sweep = %+v, %v: want the no-show result and the pass error", res, err)
	}
}

func TestTheSweepLeavesAListedAppointmentWhoseTrailerDockedSinceTheListing(t *testing.T) {
	la := &listedAppointments{}
	e := newEnvWith(t, func(d *usecases.Deps) { la.AppointmentRepo = d.Appointments; d.Appointments = la })
	ctx := context.Background()
	id := e.book(inboundCmd("D-IN", at10, at12, "ASN-1"))
	e.clock.now = at8
	must(t, e.svc.ConsumeTrailerDocked(ctx, e.eventID(), "", id, "D-YARD9", at8)) // a door the copy does not hold
	before, events := e.view(id), len(e.eventNames())
	la.ids = []string{id} // listed before the dock fact committed
	_, err := e.svc.RunRetiredDoorPass(ctx)
	must(t, err)
	if v := e.view(id); v.DoorCode != "D-YARD9" || v.Version != before.Version || len(e.eventNames()) != events {
		t.Fatalf("appointment = %+v: the trailer is physically at D-YARD9", v)
	}
}

// lockCounter counts the site and door locks a use case takes.
type lockCounter struct {
	ports.AppointmentRepo
	doorLocks int
}

func (l *lockCounter) LockDoor(ctx context.Context, door shared.DoorCode) error {
	l.doorLocks++
	return l.AppointmentRepo.LockDoor(ctx, door)
}

type calendarLockCounter struct {
	ports.CalendarRepo
	locks int
}

func (c *calendarLockCounter) GetForUpdate(ctx context.Context, site shared.SiteID) (*dockcalendar.DockCalendar, error) {
	c.locks++
	return c.CalendarRepo.GetForUpdate(ctx, site)
}

func TestRemovingASlotThatIsNoBookableDoorTakesNoLock(t *testing.T) {
	lc, cc := &lockCounter{}, &calendarLockCounter{}
	e := newEnvWith(t, func(d *usecases.Deps) {
		lc.AppointmentRepo, cc.CalendarRepo = d.Appointments, d.Calendars
		d.Appointments, d.Calendars = lc, cc
	})
	ctx := context.Background()
	must(t, e.svc.ConsumeSlotRegistered(ctx, e.eventID(), "S-01-01", "zone-dock", "Storage", "", ""))
	must(t, e.svc.ConsumeSlotDecommissioned(ctx, e.eventID(), "S-01-02"))
	if lc.doorLocks != 0 || cc.locks != 0 {
		t.Fatalf("door locks %d, calendar locks %d: a slot that is no door must only be removed", lc.doorLocks, cc.locks)
	}
	must(t, e.svc.ConsumeSlotDecommissioned(ctx, e.eventID(), "D-IN"))
	if lc.doorLocks == 0 || cc.locks == 0 {
		t.Fatalf("door locks %d, calendar locks %d: a bookable door is retired under both locks", lc.doorLocks, cc.locks)
	}
}
