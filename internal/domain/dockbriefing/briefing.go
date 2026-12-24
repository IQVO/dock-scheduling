// Package dockbriefing holds the pure counting behind the pre-shift dock
// briefing (ADR 0016, YF-34): which hours of a day have more trucks booked
// than doors that can take them. It reads no clock and no repository: the
// application hands it the closed spans of every door (the calendar's own
// Availability) and the windows of the active appointments. Pure Go, no I/O.
package dockbriefing

import (
	"slices"
	"time"

	"github.com/claudioed/dock-scheduling/internal/domain/shared"
)

// Span is a half-open interval [Start, End).
type Span struct {
	Start time.Time
	End   time.Time
}

// overlaps reports whether the two spans share any instant.
func (s Span) overlaps(o Span) bool { return s.Start.Before(o.End) && o.Start.Before(s.End) }

// Door is one door of the site with the spans in which it cannot take a truck
// (outside its operating hours, inside a closure).
type Door struct {
	Code   shared.DoorCode
	Closed []Span
}

// Hour is one hour of the day with more active appointments than open doors.
type Hour struct {
	Start        time.Time
	End          time.Time
	Appointments int
	OpenDoors    int
}

// Overbooked walks [from, to) in whole hours from `from` (the last one is cut
// at `to`) and returns, in order, the hours in which more appointments overlap
// the hour than there are open doors. A door counts as closed for the whole
// hour when it is closed for any part of it: a truck booked in the open part
// of such an hour still counts as a booking against the doors that are open
// all hour, which is what a planner looking for the hours at risk wants.
func Overbooked(from, to time.Time, doors []Door, visits []Span) []Hour {
	var out []Hour
	for start := from; start.Before(to); start = start.Add(time.Hour) {
		hour := Span{Start: start, End: minTime(start.Add(time.Hour), to)}
		n := countOverlapping(visits, hour)
		open := len(doors) - countClosed(doors, hour)
		if n > open {
			out = append(out, Hour{Start: hour.Start, End: hour.End, Appointments: n, OpenDoors: open})
		}
	}
	return out
}

func countOverlapping(visits []Span, hour Span) int {
	n := 0
	for _, v := range visits {
		if v.overlaps(hour) {
			n++
		}
	}
	return n
}

func countClosed(doors []Door, hour Span) int {
	n := 0
	for _, d := range doors {
		if slices.ContainsFunc(d.Closed, hour.overlaps) {
			n++
		}
	}
	return n
}

func minTime(a, b time.Time) time.Time {
	if b.Before(a) {
		return b
	}
	return a
}
