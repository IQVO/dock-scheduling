package dockplan_test

import (
	"fmt"
	"reflect"
	"slices"
	"testing"
	"time"

	"pgregory.net/rapid"

	"github.com/claudioed/dock-scheduling/internal/domain/dockappointment"
	"github.com/claudioed/dock-scheduling/internal/domain/dockcalendar"
	"github.com/claudioed/dock-scheduling/internal/domain/dockplan"
	"github.com/claudioed/dock-scheduling/internal/domain/shared"
)

// drawPlannerRequest draws doors with sorted, disjoint free windows (starts and ends on any
// minute, so the slot grid matters), subjects of both directions and states, a clock inside
// the day and an optional horizon.
func drawPlannerRequest(t *rapid.T) dockplan.Request {
	var lanes []dockplan.Lane
	minDoors := 1
	if rapid.IntRange(0, 9).Draw(t, "noDoors") == 0 {
		minDoors = 0
	}
	for _, door := range rapid.SliceOfNDistinct(rapid.SampledFrom([]string{"D1", "D2", "D3", "D4"}), minDoors, 3, rapid.ID[string]).Draw(t, "doors") {
		flow := rapid.SampledFrom([]shared.DockFlow{shared.FlowInbound, shared.FlowOutbound, shared.FlowBoth, shared.FlowBoth}).Draw(t, "flow")
		var free []dockcalendar.Span
		at := hm(6, 0).Add(time.Duration(rapid.IntRange(0, 120).Draw(t, "gap0")) * time.Minute)
		for i, n := 0, rapid.IntRange(0, 5).Draw(t, "spans"); i < n; i++ {
			end := at.Add(time.Duration(rapid.IntRange(1, 300).Draw(t, "spanLen")) * time.Minute)
			free = append(free, dockcalendar.Span{Start: at, End: end})
			at = end.Add(time.Duration(rapid.IntRange(0, 90).Draw(t, "gap")) * time.Minute)
		}
		lanes = append(lanes, dockplan.Lane{Door: shared.DoorCode(door), Flow: flow, Free: free})
	}
	var subjects []dockplan.Subject
	for i, n := 0, rapid.IntRange(0, 5).Draw(t, "subjects"); i < n; i++ {
		start := hm(6, 0).Add(time.Duration(rapid.IntRange(0, 24).Draw(t, "startQ")) * grain)
		subjects = append(subjects, dockplan.Subject{
			ID:               fmt.Sprintf("appt-%d", rapid.IntRange(0, 99).Draw(t, "id")*10+i),
			Version:          1,
			State:            rapid.SampledFrom([]dockappointment.State{dockappointment.Booked, dockappointment.Booked, dockappointment.Booked, dockappointment.Booked, dockappointment.Booked, dockappointment.CheckedIn}).Draw(t, "state"),
			Direction:        rapid.SampledFrom([]shared.Direction{shared.Inbound, shared.Outbound}).Draw(t, "dir"),
			Door:             shared.DoorCode(rapid.SampledFrom([]string{"D1", "D2", "D3", "D4"}).Draw(t, "ownDoor")),
			Start:            start,
			End:              start.Add(time.Duration(rapid.IntRange(1, 6).Draw(t, "lenQ")) * grain),
			CarrierSuspended: rapid.IntRange(0, 11).Draw(t, "suspended") == 0,
		})
	}
	return dockplan.Request{
		Subjects: subjects, Lanes: lanes, Granularity: grain,
		Now:     hm(6, 0).Add(time.Duration(rapid.IntRange(0, 300).Draw(t, "nowMin")) * time.Minute),
		Horizon: time.Duration(rapid.IntRange(0, 8).Draw(t, "horizonH")) * time.Hour,
	}
}

// naiveCeil rounds x up to the next whole multiple of g since the Unix epoch.
func naiveCeil(x time.Time, g time.Duration) time.Time {
	for c := x.Truncate(g); ; c = c.Add(g) {
		if !c.Before(x) {
			return c
		}
	}
}

func fitsIn(free []dockcalendar.Span, s, e time.Time) int {
	for i, f := range free {
		if !s.Before(f.Start) && !e.After(f.End) {
			return i
		}
	}
	return -1
}

// naivePropose is the reference oracle: subjects by (start, id); for each, every grid
// instant from the earliest possible start, in order, and at each instant the subject's own
// door first, then the doors by code; the first door whose flow takes the direction and
// that has one free window holding the whole slot wins; the slot is cut out of it.
func naivePropose(req dockplan.Request) dockplan.Proposal {
	subjects := append([]dockplan.Subject(nil), req.Subjects...)
	slices.SortStableFunc(subjects, func(a, b dockplan.Subject) int {
		if c := a.Start.Compare(b.Start); c != 0 {
			return c
		}
		if a.ID < b.ID {
			return -1
		}
		return 1
	})
	free := map[shared.DoorCode][]dockcalendar.Span{}
	var doors []shared.DoorCode
	flows := map[shared.DoorCode]shared.DockFlow{}
	for _, l := range req.Lanes {
		free[l.Door], flows[l.Door] = append([]dockcalendar.Span(nil), l.Free...), l.Flow
		doors = append(doors, l.Door)
	}
	slices.Sort(doors)
	var out dockplan.Proposal
	for _, s := range subjects {
		out = naivePlace(req, s, doors, flows, free, out)
	}
	return out
}

func naivePlace(req dockplan.Request, s dockplan.Subject, doors []shared.DoorCode, flows map[shared.DoorCode]shared.DockFlow, free map[shared.DoorCode][]dockcalendar.Span, out dockplan.Proposal) dockplan.Proposal {
	refuse := func(r dockplan.Reason) dockplan.Proposal {
		out.Refusals = append(out.Refusals, dockplan.Refusal{Subject: s, Reason: r})
		return out
	}
	if s.State != dockappointment.Booked {
		return refuse(dockplan.NotRescheduleable)
	}
	if s.CarrierSuspended {
		return refuse(dockplan.CarrierSuspended)
	}
	var eligible []shared.DoorCode
	for _, d := range doors {
		if flows[d].Allows(s.Direction) {
			eligible = append(eligible, d)
		}
	}
	if len(eligible) == 0 {
		return refuse(dockplan.NoDoorForDirection)
	}
	slices.SortStableFunc(eligible, func(a, b shared.DoorCode) int { // own door first, then by code
		switch {
		case a == s.Door:
			return -1
		case b == s.Door:
			return 1
		}
		return 0
	})
	earliest := naiveCeil(laterOfNaive(req.Now, s.Start), req.Granularity)
	length := s.End.Sub(s.Start)
	last := hm(23, 59).Add(24 * time.Hour)
	if req.Horizon > 0 {
		last = earliest.Add(req.Horizon)
	}
	for at := earliest; !at.After(last); at = at.Add(req.Granularity) {
		for _, d := range eligible {
			if i := fitsIn(free[d], at, at.Add(length)); i >= 0 {
				free[d] = cutOut(free[d], i, at, at.Add(length))
				out.Placements = append(out.Placements, dockplan.Placement{Subject: s, Door: d, Start: at, End: at.Add(length)})
				return out
			}
		}
	}
	return refuse(dockplan.NoSlotInHorizon)
}

// cutOut removes [s, e) from the free window i, keeping what is left on either side.
func cutOut(free []dockcalendar.Span, i int, s, e time.Time) []dockcalendar.Span {
	f := free[i]
	var rest []dockcalendar.Span
	if s.After(f.Start) {
		rest = append(rest, dockcalendar.Span{Start: f.Start, End: s})
	}
	if e.Before(f.End) {
		rest = append(rest, dockcalendar.Span{Start: e, End: f.End})
	}
	return slices.Concat(free[:i], rest, free[i+1:])
}

func laterOfNaive(a, b time.Time) time.Time {
	if a.Before(b) {
		return b
	}
	return a
}

// TestProposeMatchesNaiveScanProp: Propose equals the naive grid scan (reference oracle):
// the earliest slot of the subject's own length, on the grid, never before now or the
// subject's own start, inside one free window of a door that takes the direction, within
// the horizon, own door then lower code on a tie, one placement never reused by the next.
func TestProposeMatchesNaiveScanProp(t *testing.T) {
	rapid.Check(t, func(t *rapid.T) {
		req := drawPlannerRequest(t)
		got, want := dockplan.Propose(req), naivePropose(req)
		if !reflect.DeepEqual(got, want) {
			t.Fatalf("Propose diverged from the naive scan\nrequest %+v\ngot  %+v\nwant %+v", req, got, want)
		}
	})
}

// TestProposeIgnoresInputOrderProp: a metamorphic relation: shuffling the subjects and the
// lanes gives the same proposal, and Propose never mutates its request.
func TestProposeIgnoresInputOrderProp(t *testing.T) {
	rapid.Check(t, func(t *rapid.T) {
		req := drawPlannerRequest(t)
		seen := map[string]bool{}
		for _, s := range req.Subjects { // ids are unique in a real request
			if seen[s.ID] {
				t.Skip("duplicate subject id")
			}
			seen[s.ID] = true
		}
		before := fmt.Sprintf("%+v", req)
		first := dockplan.Propose(req)
		if fmt.Sprintf("%+v", req) != before {
			t.Fatal("Propose mutated its request")
		}
		shuffled := req
		shuffled.Subjects = rapid.Permutation(req.Subjects).Draw(t, "subjects")
		shuffled.Lanes = rapid.Permutation(req.Lanes).Draw(t, "lanes")
		if again := dockplan.Propose(shuffled); !reflect.DeepEqual(first, again) {
			t.Fatalf("the order of the input changed the proposal\n%+v\n%+v", first, again)
		}
	})
}

// TestPolicyClassifyProp: Classify against the naive reading of ADR 0016: off (zero grace)
// or not yet started is NOT_LATE; then IN_GRACE up to and including start+grace; then
// WAITING before start+max(noShowAfter, grace); NO_SHOW from then on. As now moves forward
// the verdict never goes back (NOT_LATE < IN_GRACE < WAITING < NO_SHOW).
func TestPolicyClassifyProp(t *testing.T) {
	order := map[dockplan.Verdict]int{dockplan.NotLate: 0, dockplan.InGrace: 1, dockplan.Waiting: 2, dockplan.NoShow: 3}
	rapid.Check(t, func(t *rapid.T) {
		p := dockplan.Policy{
			Grace:       time.Duration(rapid.IntRange(0, 120).Draw(t, "graceMin")) * time.Minute,
			NoShowAfter: time.Duration(rapid.IntRange(0, 180).Draw(t, "afterMin")) * time.Minute,
		}
		start := hm(8, 0)
		noShowAt := start.Add(p.NoShowAfter)
		if p.NoShowAfter < p.Grace {
			noShowAt = start.Add(p.Grace)
		}
		if !p.NoShowAt(start).Equal(noShowAt) || p.Enabled() != (p.Grace != 0) {
			t.Fatalf("policy %+v: NoShowAt %v want %v, Enabled %v", p, p.NoShowAt(start), noShowAt, p.Enabled())
		}
		prev := dockplan.NotLate
		for off := -2; off <= 200; off++ {
			now := start.Add(time.Duration(off) * time.Minute)
			want := dockplan.NoShow
			switch {
			case p.Grace == 0 || off <= 0:
				want = dockplan.NotLate
			case now.Compare(start.Add(p.Grace)) <= 0:
				want = dockplan.InGrace
			case now.Before(noShowAt):
				want = dockplan.Waiting
			}
			got := p.Classify(start, now)
			if got != want || order[got] < order[prev] {
				t.Fatalf("policy %+v at start%+dm: %s (previous %s), want %s", p, off, got, prev, want)
			}
			prev = got
		}
	})
}
