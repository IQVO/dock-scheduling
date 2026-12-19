package dockbriefing_test

import (
	"reflect"
	"testing"
	"time"

	"pgregory.net/rapid"

	"github.com/claudioed/dock-scheduling/internal/domain/dockbriefing"
)

func drawBriefSpan(t *rapid.T, label string) dockbriefing.Span {
	s := hm(0, 0).Add(time.Duration(rapid.IntRange(0, 24*60).Draw(t, label+"Start")) * time.Minute)
	return dockbriefing.Span{Start: s, End: s.Add(time.Duration(rapid.IntRange(1, 300).Draw(t, label+"Len")) * time.Minute)}
}

func drawBriefing(t *rapid.T) (from, to time.Time, doors []dockbriefing.Door, visits []dockbriefing.Span) {
	from = hm(0, 0).Add(time.Duration(rapid.IntRange(0, 12*60).Draw(t, "fromMin")) * time.Minute)
	to = from.Add(time.Duration(rapid.IntRange(0, 14*60).Draw(t, "rangeMin")) * time.Minute)
	for i, n := 0, rapid.IntRange(0, 4).Draw(t, "doors"); i < n; i++ {
		var closed []dockbriefing.Span
		for j, m := 0, rapid.IntRange(0, 3).Draw(t, "closed"); j < m; j++ {
			closed = append(closed, drawBriefSpan(t, "closed"))
		}
		doors = append(doors, dockbriefing.Door{Code: "D", Closed: closed})
	}
	for i, n := 0, rapid.IntRange(0, 8).Draw(t, "visits"); i < n; i++ {
		visits = append(visits, drawBriefSpan(t, "visit"))
	}
	return from, to, doors, visits
}

// coversMinute reports whether the half-open span holds the minute starting at x.
func coversMinute(s dockbriefing.Span, x time.Time) bool {
	return !x.Before(s.Start) && x.Before(s.End)
}

// touchesMinutes reports whether the span holds one of the minutes of [start, end).
func touchesMinutes(s dockbriefing.Span, start, end time.Time) bool {
	for x := start; x.Before(end); x = x.Add(time.Minute) {
		if coversMinute(s, x) {
			return true
		}
	}
	return false
}

func closedInMinutes(d dockbriefing.Door, start, end time.Time) bool {
	for _, c := range d.Closed {
		if touchesMinutes(c, start, end) {
			return true
		}
	}
	return false
}

// naiveOverbooked is the reference oracle on the minute grid every drawn instant sits on:
// for each whole hour from `from` (the last cut at `to`), a visit counts when it holds one
// of the hour's minutes, a door is closed when one of its closed spans holds one of them.
func naiveOverbooked(from, to time.Time, doors []dockbriefing.Door, visits []dockbriefing.Span) []dockbriefing.Hour {
	var out []dockbriefing.Hour
	for start := from; start.Before(to); start = start.Add(time.Hour) {
		end := start.Add(time.Hour)
		if end.After(to) {
			end = to
		}
		n, closed := 0, 0
		for _, v := range visits {
			if touchesMinutes(v, start, end) {
				n++
			}
		}
		for _, d := range doors {
			if closedInMinutes(d, start, end) {
				closed++
			}
		}
		if n > len(doors)-closed {
			out = append(out, dockbriefing.Hour{Start: start, End: end, Appointments: n, OpenDoors: len(doors) - closed})
		}
	}
	return out
}

// TestOverbookedMatchesMinuteScanProp: Overbooked equals the minute-by-minute scan
// (reference oracle): the hours in order, cut at `to`, each listed exactly when more visits
// touch it than doors are open all of it, with both counts.
func TestOverbookedMatchesMinuteScanProp(t *testing.T) {
	rapid.Check(t, func(t *rapid.T) {
		from, to, doors, visits := drawBriefing(t)
		got, want := dockbriefing.Overbooked(from, to, doors, visits), naiveOverbooked(from, to, doors, visits)
		if !reflect.DeepEqual(got, want) {
			t.Fatalf("Overbooked(%v, %v)\ngot  %+v\nwant %+v", from, to, got, want)
		}
	})
}

// TestOverbookedIsMonotoneProp: metamorphic relations: one more visit never removes an
// overbooked hour (and never lowers its count); one more door that is never closed never
// adds an hour; the visits' order does not matter.
func TestOverbookedIsMonotoneProp(t *testing.T) {
	rapid.Check(t, func(t *rapid.T) {
		from, to, doors, visits := drawBriefing(t)
		base := dockbriefing.Overbooked(from, to, doors, visits)
		more := dockbriefing.Overbooked(from, to, doors, append(append([]dockbriefing.Span(nil), visits...), drawBriefSpan(t, "extra")))
		counts := map[time.Time]int{}
		for _, h := range more {
			counts[h.Start] = h.Appointments
		}
		for _, h := range base {
			if c, ok := counts[h.Start]; !ok || c < h.Appointments {
				t.Fatalf("one more visit dropped or lowered the hour %+v: %+v", h, more)
			}
		}
		extraDoor := dockbriefing.Overbooked(from, to, append(append([]dockbriefing.Door(nil), doors...), dockbriefing.Door{Code: "X"}), visits)
		if len(extraDoor) > len(base) {
			t.Fatalf("an always-open door added hours: %+v -> %+v", base, extraDoor)
		}
		if shuffled := dockbriefing.Overbooked(from, to, doors, rapid.Permutation(visits).Draw(t, "order")); !reflect.DeepEqual(shuffled, base) {
			t.Fatalf("the visits' order changed the result: %+v vs %+v", base, shuffled)
		}
	})
}
