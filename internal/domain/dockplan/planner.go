package dockplan

import (
	"slices"
	"strings"
	"time"

	"github.com/claudioed/dock-scheduling/internal/domain/dockappointment"
	"github.com/claudioed/dock-scheduling/internal/domain/dockcalendar"
	"github.com/claudioed/dock-scheduling/internal/domain/shared"
)

// Subject is one appointment the plan is about, as the planner needs to know it.
type Subject struct {
	ID        string
	Version   int64
	State     dockappointment.State
	Direction shared.Direction
	Door      shared.DoorCode
	Start     time.Time
	End       time.Time
	// CarrierSuspended is true when the carrier is suspended in the registry (the move would be refused).
	CarrierSuspended bool
}

// Lane is one door the planner may place into: its dock flow and the free
// windows dockcalendar.Availability reports for it (already cut on the slot
// grid, already minus the hours, the closures and every active appointment).
type Lane struct {
	Door shared.DoorCode
	Flow shared.DockFlow
	Free []dockcalendar.Span
}

// Request is everything the planner decides from. Now is the caller's clock.
type Request struct {
	Subjects    []Subject
	Lanes       []Lane
	Now         time.Time
	Granularity time.Duration
	// Horizon bounds the search: a slot must START within Horizon of the
	// subject's earliest possible start (the later of Now and its own window
	// start). Zero means no bound.
	Horizon time.Duration
}

// Placement is one appointment's earliest valid slot.
type Placement struct {
	Subject Subject
	Door    shared.DoorCode
	Start   time.Time
	End     time.Time
}

// Refusal is one appointment the planner could not place.
type Refusal struct {
	Subject Subject
	Reason  Reason
}

// Proposal is the planner's answer: placements and refusals, each in the
// order the subjects were considered (window start, then id).
type Proposal struct {
	Placements []Placement
	Refusals   []Refusal
}

// Propose finds, for every subject, the earliest slot at or after the later of
// Now and its own window start, of its own length, starting no later than
// Horizon after that, on a door whose flow takes its direction. Ties go to the subject's own door, then the lower door code.
// A placed slot is taken out of the lane, so no two placements overlap. The
// result is a pure function of the request: the same request always gives the
// same proposal.
func Propose(req Request) Proposal {
	subjects := append([]Subject(nil), req.Subjects...)
	slices.SortStableFunc(subjects, func(a, b Subject) int {
		if c := a.Start.Compare(b.Start); c != 0 {
			return c
		}
		return strings.Compare(a.ID, b.ID)
	})
	lanes := cloneLanes(req.Lanes)
	var out Proposal
	for _, s := range subjects {
		p, reason := place(s, lanes, req)
		if reason != "" {
			out.Refusals = append(out.Refusals, Refusal{Subject: s, Reason: reason})
			continue
		}
		out.Placements = append(out.Placements, p)
	}
	return out
}

func cloneLanes(in []Lane) []Lane {
	lanes := make([]Lane, len(in))
	for i, l := range in {
		lanes[i] = Lane{Door: l.Door, Flow: l.Flow, Free: append([]dockcalendar.Span(nil), l.Free...)}
	}
	slices.SortStableFunc(lanes, func(a, b Lane) int { return strings.Compare(string(a.Door), string(b.Door)) })
	return lanes
}

// place chooses the slot of one subject and takes it out of its lane.
func place(s Subject, lanes []Lane, req Request) (Placement, Reason) {
	if s.State != dockappointment.Booked {
		return Placement{}, NotRescheduleable
	}
	if s.CarrierSuspended {
		return Placement{}, CarrierSuspended
	}
	earliest := roundUp(laterOf(req.Now, s.Start), req.Granularity)
	length := s.End.Sub(s.Start)
	best, bestLane, bestSpan := time.Time{}, -1, 0
	eligible := false
	for li, l := range lanes {
		if !l.Flow.Allows(s.Direction) {
			continue
		}
		eligible = true
		start, si, ok := firstFit(l.Free, earliest, length, req.Granularity, req.Horizon)
		if !ok {
			continue
		}
		if bestLane < 0 || start.Before(best) || (start.Equal(best) && l.Door == s.Door) {
			best, bestLane, bestSpan = start, li, si
		}
	}
	if !eligible {
		return Placement{}, NoDoorForDirection
	}
	if bestLane < 0 {
		return Placement{}, NoSlotInHorizon
	}
	end := best.Add(length)
	lanes[bestLane].Free = carve(lanes[bestLane].Free, bestSpan, best, end)
	return Placement{Subject: s, Door: lanes[bestLane].Door, Start: best, End: end}, ""
}

// firstFit returns the earliest start at or after earliest that fits length in
// one of the free windows (sorted by start), with the index of that window; a
// start later than earliest+horizon (horizon > 0) is out of reach.
func firstFit(free []dockcalendar.Span, earliest time.Time, length, grain, horizon time.Duration) (time.Time, int, bool) {
	for i, f := range free {
		start := roundUp(laterOf(f.Start, earliest), grain)
		if horizon > 0 && start.After(earliest.Add(horizon)) {
			break
		}
		if !start.Add(length).After(f.End) {
			return start, i, true
		}
	}
	return time.Time{}, 0, false
}

// carve removes [start, end) from free[i], keeping the remainders.
func carve(free []dockcalendar.Span, i int, start, end time.Time) []dockcalendar.Span {
	f := free[i]
	var rest []dockcalendar.Span
	if start.After(f.Start) {
		rest = append(rest, dockcalendar.Span{Start: f.Start, End: start})
	}
	if end.Before(f.End) {
		rest = append(rest, dockcalendar.Span{Start: end, End: f.End})
	}
	out := append([]dockcalendar.Span(nil), free[:i]...)
	out = append(out, rest...)
	return append(out, free[i+1:]...)
}

func laterOf(a, b time.Time) time.Time {
	if a.After(b) {
		return a
	}
	return b
}

// roundUp rounds t up to the slot grid (whole multiples of g since the Unix
// epoch, the grid dockappointment.NewWindow enforces); g <= 0 keeps t.
func roundUp(t time.Time, g time.Duration) time.Time {
	if g <= 0 {
		return t
	}
	step := int64(g / time.Second)
	secs := t.Unix()
	r := time.Unix(secs-secs%step, 0).UTC()
	if r.Before(t) {
		r = r.Add(g)
	}
	return r
}
