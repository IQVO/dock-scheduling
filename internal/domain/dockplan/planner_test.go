package dockplan_test

import (
	"reflect"
	"testing"
	"time"

	"github.com/claudioed/dock-scheduling/internal/domain/dockappointment"
	"github.com/claudioed/dock-scheduling/internal/domain/dockcalendar"
	"github.com/claudioed/dock-scheduling/internal/domain/dockplan"
	"github.com/claudioed/dock-scheduling/internal/domain/shared"
)

var day = time.Date(2030, 1, 7, 0, 0, 0, 0, time.UTC) // a Monday

func hm(h, m int) time.Time {
	return day.Add(time.Duration(h)*time.Hour + time.Duration(m)*time.Minute)
}

const grain = 15 * time.Minute

func free(sh, sm, eh, em int) dockcalendar.Span {
	return dockcalendar.Span{Start: hm(sh, sm), End: hm(eh, em)}
}

func subject(id string, door string, dir shared.Direction, sh, eh int) dockplan.Subject {
	return dockplan.Subject{ID: id, Version: 3, State: dockappointment.Booked, Direction: dir, Door: shared.DoorCode(door), Start: hm(sh, 0), End: hm(eh, 0)}
}

func lane(door string, flow shared.DockFlow, spans ...dockcalendar.Span) dockplan.Lane {
	return dockplan.Lane{Door: shared.DoorCode(door), Flow: flow, Free: spans}
}

func propose(now time.Time, subjects []dockplan.Subject, lanes ...dockplan.Lane) dockplan.Proposal {
	return dockplan.Propose(dockplan.Request{Subjects: subjects, Lanes: lanes, Now: now, Granularity: grain})
}

func slot(p dockplan.Placement) [3]string {
	return [3]string{string(p.Door), p.Start.Format("15:04"), p.End.Format("15:04")}
}

func TestTheEarliestSlotOfTheSameLengthWins(t *testing.T) {
	got := propose(hm(6, 0), []dockplan.Subject{subject("a", "D1", shared.Inbound, 8, 10)},
		lane("D2", shared.FlowBoth, free(7, 0, 12, 0)))
	if len(got.Refusals) != 0 || len(got.Placements) != 1 {
		t.Fatalf("proposal = %+v", got)
	}
	// Never earlier than the appointment's own window start: the carrier is already on the road for it.
	if s := slot(got.Placements[0]); s != [3]string{"D2", "08:00", "10:00"} {
		t.Fatalf("slot = %v, want D2 08:00-10:00", s)
	}
}

func TestNeverBeforeNow(t *testing.T) {
	got := propose(hm(8, 20), []dockplan.Subject{subject("a", "D1", shared.Inbound, 8, 9)},
		lane("D2", shared.FlowBoth, free(7, 0, 12, 0)))
	if s := slot(got.Placements[0]); s != [3]string{"D2", "08:30", "09:30"} {
		t.Fatalf("slot = %v, want the grid slot after now, D2 08:30-09:30", s)
	}
}

func TestAStartOnTheGridIsKeptAndOneOffTheGridRoundsUp(t *testing.T) {
	a := subject("a", "D1", shared.Inbound, 8, 9)
	got := propose(hm(8, 0), []dockplan.Subject{a}, lane("D2", shared.FlowBoth, free(8, 0, 12, 0)))
	if s := slot(got.Placements[0]); s[1] != "08:00" {
		t.Fatalf("on-grid start moved: %v", s)
	}
	got = propose(hm(6, 0), []dockplan.Subject{a}, lane("D2", shared.FlowBoth, dockcalendar.Span{Start: hm(8, 10), End: hm(12, 0)}))
	if s := slot(got.Placements[0]); s[1] != "08:15" {
		t.Fatalf("off-grid free window start must round up to 08:15: %v", s)
	}
	got = propose(hm(6, 0), []dockplan.Subject{a}, lane("D2", shared.FlowBoth, dockcalendar.Span{Start: hm(8, 10), End: hm(9, 10)}))
	if len(got.Placements) != 0 || got.Refusals[0].Reason != dockplan.NoSlotInHorizon {
		t.Fatalf("a window that no longer fits after rounding must refuse: %+v", got)
	}
}

func TestAFreeWindowThatFitsExactlyIsUsedAndOneMinuteShortIsNot(t *testing.T) {
	a := subject("a", "D1", shared.Inbound, 8, 10)
	got := propose(hm(6, 0), []dockplan.Subject{a}, lane("D2", shared.FlowBoth, free(10, 0, 12, 0)))
	if s := slot(got.Placements[0]); s != [3]string{"D2", "10:00", "12:00"} {
		t.Fatalf("exact fit not used: %v", s)
	}
	got = propose(hm(6, 0), []dockplan.Subject{a}, lane("D2", shared.FlowBoth, free(10, 0, 11, 45)))
	if got.Refusals[0].Reason != dockplan.NoSlotInHorizon {
		t.Fatalf("a 1h45 window cannot take 2h: %+v", got)
	}
}

func TestTheSecondFreeWindowIsUsedWhenTheFirstIsTooShort(t *testing.T) {
	a := subject("a", "D1", shared.Inbound, 8, 10)
	got := propose(hm(6, 0), []dockplan.Subject{a}, lane("D2", shared.FlowBoth, free(8, 0, 9, 0), free(11, 0, 14, 0)))
	if s := slot(got.Placements[0]); s != [3]string{"D2", "11:00", "13:00"} {
		t.Fatalf("slot = %v", s)
	}
}

func TestTheEarliestDoorWinsAndATieGoesToTheOwnDoorThenTheLowerCode(t *testing.T) {
	a := subject("a", "D3", shared.Inbound, 8, 9)
	same := func(door string) dockplan.Lane { return lane(door, shared.FlowBoth, free(8, 0, 12, 0)) }
	got := propose(hm(6, 0), []dockplan.Subject{a}, same("D1"), same("D3"), same("D2"))
	if got.Placements[0].Door != "D3" {
		t.Fatalf("tie: the appointment's own door must win, got %s", got.Placements[0].Door)
	}
	b := subject("b", "D9", shared.Inbound, 8, 9)
	got = propose(hm(6, 0), []dockplan.Subject{b}, same("D2"), same("D1"))
	if got.Placements[0].Door != "D1" {
		t.Fatalf("tie without an own door: the lower code must win, got %s", got.Placements[0].Door)
	}
	got = propose(hm(6, 0), []dockplan.Subject{b}, lane("D1", shared.FlowBoth, free(9, 0, 12, 0)), lane("D2", shared.FlowBoth, free(8, 0, 12, 0)))
	if got.Placements[0].Door != "D2" || got.Placements[0].Start != hm(8, 0) {
		t.Fatalf("the earlier slot on a higher door must win: %+v", got.Placements[0])
	}
	// A later door that starts earlier replaces an earlier-listed one; a later door that starts later does not.
	got = propose(hm(6, 0), []dockplan.Subject{b}, lane("D1", shared.FlowBoth, free(8, 0, 12, 0)), lane("D2", shared.FlowBoth, free(9, 0, 12, 0)))
	if got.Placements[0].Door != "D1" {
		t.Fatalf("got %+v", got.Placements[0])
	}
}

func TestADoorOfAnotherFlowIsNeverUsed(t *testing.T) {
	a := subject("a", "D1", shared.Outbound, 8, 9)
	got := propose(hm(6, 0), []dockplan.Subject{a}, lane("D2", shared.FlowInbound, free(8, 0, 12, 0)))
	if len(got.Placements) != 0 || got.Refusals[0].Reason != dockplan.NoDoorForDirection {
		t.Fatalf("an inbound-only door must not take an outbound appointment: %+v", got)
	}
	got = propose(hm(6, 0), []dockplan.Subject{a}, lane("D2", shared.FlowInbound, free(8, 0, 12, 0)), lane("D3", shared.FlowOutbound, free(8, 0, 12, 0)))
	if got.Placements[0].Door != "D3" {
		t.Fatalf("got %+v", got.Placements[0])
	}
	got = propose(hm(6, 0), []dockplan.Subject{a})
	if got.Refusals[0].Reason != dockplan.NoDoorForDirection {
		t.Fatalf("no lane at all: %+v", got)
	}
}

func TestOnePlacementTakesTheSlotAwayFromTheNextAppointment(t *testing.T) {
	a := subject("a", "D1", shared.Inbound, 8, 9)
	b := subject("b", "D1", shared.Inbound, 8, 9)
	got := propose(hm(6, 0), []dockplan.Subject{b, a}, lane("D2", shared.FlowBoth, free(8, 0, 11, 0)))
	if len(got.Placements) != 2 {
		t.Fatalf("proposal = %+v", got)
	}
	// Order is window start then id, whatever the input order.
	if got.Placements[0].Subject.ID != "a" || slot(got.Placements[0]) != [3]string{"D2", "08:00", "09:00"} || slot(got.Placements[1]) != [3]string{"D2", "09:00", "10:00"} {
		t.Fatalf("placements = %+v", got.Placements)
	}
}

func TestACarvedWindowKeepsBothRemainders(t *testing.T) {
	a := subject("a", "D1", shared.Inbound, 9, 10)
	b := subject("b", "D1", shared.Inbound, 8, 9)
	c := subject("c", "D1", shared.Inbound, 10, 11)
	got := propose(hm(6, 0), []dockplan.Subject{a, b, c}, lane("D2", shared.FlowBoth, free(8, 0, 12, 0)))
	want := [][3]string{{"D2", "08:00", "09:00"}, {"D2", "09:00", "10:00"}, {"D2", "10:00", "11:00"}}
	var gotSlots [][3]string
	for _, p := range got.Placements {
		gotSlots = append(gotSlots, slot(p))
	}
	if !reflect.DeepEqual(gotSlots, want) {
		t.Fatalf("slots = %v, want %v", gotSlots, want)
	}
	// Carving the middle of a window leaves the head and the tail usable.
	mid := subject("m", "D1", shared.Inbound, 9, 10)
	rest := subject("r", "D1", shared.Inbound, 12, 13)
	got = propose(hm(6, 0), []dockplan.Subject{mid, rest}, lane("D2", shared.FlowBoth, free(8, 0, 13, 0)))
	if slot(got.Placements[0]) != [3]string{"D2", "09:00", "10:00"} || slot(got.Placements[1]) != [3]string{"D2", "12:00", "13:00"} {
		t.Fatalf("placements = %+v", got.Placements)
	}
	head := subject("h", "D1", shared.Inbound, 8, 9)
	tail := subject("t", "D1", shared.Inbound, 10, 11)
	ordered := []dockplan.Subject{mid, head, tail}
	got = propose(hm(6, 0), ordered, lane("D2", shared.FlowBoth, free(8, 0, 11, 0)))
	if len(got.Placements) != 3 {
		t.Fatalf("the head, the middle and the tail of one window must all be placed: %+v", got)
	}
}

func TestTheRequestIsNotMutated(t *testing.T) {
	subjects := []dockplan.Subject{subject("b", "D1", shared.Inbound, 9, 10), subject("a", "D1", shared.Inbound, 8, 9)}
	lanes := []dockplan.Lane{lane("D2", shared.FlowBoth, free(8, 0, 12, 0)), lane("D1", shared.FlowBoth, free(8, 0, 12, 0))}
	before := reflect.ValueOf(lanes[0].Free).Pointer()
	_ = propose(hm(6, 0), subjects, lanes...)
	if subjects[0].ID != "b" || lanes[0].Door != "D2" || len(lanes[0].Free) != 1 || lanes[0].Free[0] != free(8, 0, 12, 0) || reflect.ValueOf(lanes[0].Free).Pointer() != before {
		t.Fatalf("Propose mutated its input: %+v %+v", subjects, lanes)
	}
}

func TestTheSameRequestGivesTheSameProposal(t *testing.T) {
	subjects := []dockplan.Subject{subject("b", "D1", shared.Inbound, 8, 9), subject("a", "D1", shared.Inbound, 8, 9), subject("c", "D2", shared.Outbound, 8, 10)}
	lanes := []dockplan.Lane{lane("D3", shared.FlowBoth, free(8, 0, 14, 0)), lane("D4", shared.FlowBoth, free(8, 0, 14, 0))}
	first := propose(hm(6, 0), subjects, lanes...)
	for i := 0; i < 20; i++ {
		if again := propose(hm(6, 0), subjects, lanes...); !reflect.DeepEqual(first, again) {
			t.Fatalf("run %d differs:\n%+v\n%+v", i, first, again)
		}
	}
}

func TestOnlyABookedAppointmentMovesAndASuspendedCarrierIsNamed(t *testing.T) {
	in := subject("in", "D1", shared.Inbound, 8, 9)
	in.State = dockappointment.CheckedIn
	sus := subject("sus", "D1", shared.Inbound, 8, 9)
	sus.CarrierSuspended = true
	both := subject("both", "D1", shared.Inbound, 8, 9)
	both.State, both.CarrierSuspended = dockappointment.CheckedIn, true
	got := propose(hm(6, 0), []dockplan.Subject{in, sus, both}, lane("D2", shared.FlowBoth, free(8, 0, 12, 0)))
	reasons := map[string]dockplan.Reason{}
	for _, r := range got.Refusals {
		reasons[r.Subject.ID] = r.Reason
	}
	if len(got.Placements) != 0 || reasons["in"] != dockplan.NotRescheduleable || reasons["sus"] != dockplan.CarrierSuspended || reasons["both"] != dockplan.NotRescheduleable {
		t.Fatalf("proposal = %+v", got)
	}
}

func TestARefusalDoesNotConsumeCapacity(t *testing.T) {
	sus := subject("a", "D1", shared.Inbound, 8, 9)
	sus.CarrierSuspended = true
	ok := subject("b", "D1", shared.Inbound, 8, 9)
	got := propose(hm(6, 0), []dockplan.Subject{sus, ok}, lane("D2", shared.FlowBoth, free(8, 0, 9, 0)))
	if len(got.Placements) != 1 || got.Placements[0].Subject.ID != "b" || got.Placements[0].Start != hm(8, 0) {
		t.Fatalf("proposal = %+v", got)
	}
}

func TestNoGranularityKeepsTheTimeAsIs(t *testing.T) {
	a := subject("a", "D1", shared.Inbound, 8, 9)
	got := dockplan.Propose(dockplan.Request{Subjects: []dockplan.Subject{a}, Lanes: []dockplan.Lane{lane("D2", shared.FlowBoth, dockcalendar.Span{Start: hm(8, 7), End: hm(12, 0)})}, Now: hm(6, 0)})
	if got.Placements[0].Start != hm(8, 7) {
		t.Fatalf("start = %v", got.Placements[0].Start)
	}
}

func TestAStartWithFractionalSecondsRoundsUpToTheNextSlot(t *testing.T) {
	a := subject("a", "D1", shared.Inbound, 8, 9)
	now := hm(8, 0).Add(500 * time.Millisecond)
	got := propose(now, []dockplan.Subject{a}, lane("D2", shared.FlowBoth, free(8, 0, 12, 0)))
	if got.Placements[0].Start != hm(8, 15) {
		t.Fatalf("start = %v, want 08:15", got.Placements[0].Start)
	}
}

func TestAStartBeyondTheHorizonOfTheAppointmentIsNotOffered(t *testing.T) {
	a := subject("a", "D1", shared.Inbound, 8, 9)
	req := func(h time.Duration, spans ...dockcalendar.Span) dockplan.Proposal {
		return dockplan.Propose(dockplan.Request{Subjects: []dockplan.Subject{a}, Lanes: []dockplan.Lane{lane("D2", shared.FlowBoth, spans...)}, Now: hm(6, 0), Granularity: grain, Horizon: h})
	}
	// The earliest start is 08:00 (its own window start); with a 2 hour horizon the latest start is 10:00.
	if got := req(2*time.Hour, free(10, 0, 12, 0)); len(got.Placements) != 1 || got.Placements[0].Start != hm(10, 0) {
		t.Fatalf("a start exactly at the horizon is allowed: %+v", got)
	}
	if got := req(2*time.Hour, free(10, 15, 12, 0)); len(got.Placements) != 0 || got.Refusals[0].Reason != dockplan.NoSlotInHorizon {
		t.Fatalf("a start 15 minutes past the horizon is not: %+v", got)
	}
	if got := req(0, free(20, 0, 22, 0)); len(got.Placements) != 1 {
		t.Fatalf("no horizon means no bound: %+v", got)
	}
	// A window that opens before the limit but whose usable start is past it (rounding) is out of reach.
	if got := req(2*time.Hour, dockcalendar.Span{Start: hm(10, 5), End: hm(14, 0)}); len(got.Placements) != 0 {
		t.Fatalf("the rounded start 10:15 is past the limit: %+v", got)
	}
	// The horizon counts from the later of now and the appointment's window start.
	late := dockplan.Propose(dockplan.Request{Subjects: []dockplan.Subject{a}, Lanes: []dockplan.Lane{lane("D2", shared.FlowBoth, free(9, 0, 12, 0))}, Now: hm(8, 30), Granularity: grain, Horizon: time.Hour})
	if len(late.Placements) != 1 || late.Placements[0].Start != hm(9, 0) {
		t.Fatalf("now 08:30 + 1h allows a start up to 09:30; the free window opens at 09:00: %+v", late)
	}
	tooLate := dockplan.Propose(dockplan.Request{Subjects: []dockplan.Subject{a}, Lanes: []dockplan.Lane{lane("D2", shared.FlowBoth, free(10, 0, 12, 0))}, Now: hm(8, 30), Granularity: grain, Horizon: time.Hour})
	if len(tooLate.Placements) != 0 {
		t.Fatalf("10:00 is past 08:30 + 1h: %+v", tooLate)
	}
}
