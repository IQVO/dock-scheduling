package usecases_test

import (
	"context"
	"slices"
	"testing"
	"time"

	"github.com/claudioed/dock-scheduling/internal/application/views"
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
