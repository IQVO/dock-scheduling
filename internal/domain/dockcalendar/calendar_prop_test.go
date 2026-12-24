package dockcalendar_test

import (
	"errors"
	"fmt"
	"sort"
	"testing"
	"time"

	"pgregory.net/rapid"

	dc "github.com/claudioed/dock-scheduling/internal/domain/dockcalendar"
	"github.com/claudioed/dock-scheduling/internal/domain/shared"
)

// propMonday is a Monday 00:00 UTC; the drawn week runs from it.
var propMonday = time.Date(2026, 11, 9, 0, 0, 0, 0, time.UTC)

const propDoor = shared.DoorCode("D1")

var propWeekdays = []dc.Weekday{dc.Mon, dc.Tue, dc.Wed, dc.Thu, dc.Fri, dc.Sat, dc.Sun}

func propClock(minutes int) string { return fmt.Sprintf("%02d:%02d", minutes/60, minutes%60) }

func drawHours(t *rapid.T) []dc.OperatingHours {
	if !rapid.Bool().Draw(t, "hours") {
		return nil
	}
	tz := rapid.SampledFrom([]string{"UTC", "America/Sao_Paulo", "Asia/Kolkata"}).Draw(t, "tz")
	var rows []dc.OperatingHours
	for _, wd := range propWeekdays {
		if !rapid.Bool().Draw(t, "open-"+string(wd)) {
			continue
		}
		opens := rapid.IntRange(0, 22).Draw(t, "opens") * 60
		closes := opens + rapid.IntRange(1, 12).Draw(t, "hoursOpen")*60
		closeAt := propClock(closes)
		if closes >= 1440 {
			closeAt = "24:00"
		}
		r, err := dc.NewOperatingHours("", wd, propClock(opens), closeAt, tz)
		if err != nil {
			t.Fatalf("hours %s %d-%d: %v", wd, opens, closes, err)
		}
		rows = append(rows, r)
	}
	return rows
}

func drawClosures(t *rapid.T, c *dc.DockCalendar) {
	for i, n := 0, rapid.IntRange(0, 4).Draw(t, "closures"); i < n; i++ {
		from := propMonday.Add(time.Duration(rapid.IntRange(0, 7*24*4).Draw(t, "closeFrom")) * 15 * time.Minute)
		to := from.Add(time.Duration(rapid.IntRange(1, 24).Draw(t, "closeLen")) * 15 * time.Minute)
		id := fmt.Sprintf("clo-%08x-e89b-12d3-a456-426614174001", i)
		door := rapid.SampledFrom([]string{"D1", "D1", "D2"}).Draw(t, "closeDoor")
		if _, _, err := c.ScheduleClosure(id, door, from, to, "maintenance", nil, propMonday); err != nil && !errors.Is(err, dc.ErrOverlappingClosure) {
			t.Fatalf("schedule closure: %v", err)
		}
		if rapid.IntRange(0, 4).Draw(t, "lift") == 0 {
			_, _, _ = c.LiftClosure(id, propMonday)
		}
	}
}

func drawCalendar(t *rapid.T) *dc.DockCalendar {
	c, err := dc.New("WH1")
	if err != nil {
		t.Fatal(err)
	}
	s := dc.DefaultSettings()
	s.SlotGranularityMinutes = rapid.SampledFrom([]int{5, 15, 30, 60}).Draw(t, "granularity")
	if err := c.DeclareSettings(s); err != nil {
		t.Fatal(err)
	}
	if _, err := c.DeclareOperatingHours(drawHours(t), nil, propMonday); err != nil {
		t.Fatal(err)
	}
	drawClosures(t, c)
	return c
}

func drawSpans(t *rapid.T, from time.Time) []dc.Span {
	var out []dc.Span
	for i, n := 0, rapid.IntRange(0, 5).Draw(t, "appointments"); i < n; i++ {
		s := from.Add(time.Duration(rapid.IntRange(-8, 400).Draw(t, "apptStart")) * 15 * time.Minute)
		out = append(out, dc.Span{Start: s, End: s.Add(time.Duration(rapid.IntRange(1, 12).Draw(t, "apptLen")) * 15 * time.Minute), Ref: fmt.Sprintf("appt-%d", i)})
	}
	return out
}

func spanOverlaps(a, b dc.Span) bool { return a.Start.Before(b.End) && b.Start.Before(a.End) }

// checkFreeSpan asserts one free window against the range, the grid, its predecessor, the
// busy spans and CheckWindow.
func checkFreeSpan(t *rapid.T, c *dc.DockCalendar, f dc.Span, prev *dc.Span, busy []dc.Span, from, to time.Time, minLen time.Duration) {
	g := c.Settings().Granularity()
	if f.Start.Before(from) || f.End.After(to) || !f.End.After(f.Start) {
		t.Fatalf("free %v-%v outside %v-%v or empty", f.Start, f.End, from, to)
	}
	if f.Start.Unix()%int64(g/time.Second) != 0 || f.End.Unix()%int64(g/time.Second) != 0 || f.End.Sub(f.Start) < max(g, minLen) {
		t.Fatalf("free %v-%v is off the %v grid or shorter than %v", f.Start, f.End, g, max(g, minLen))
	}
	if prev != nil && f.Start.Before(prev.End) {
		t.Fatalf("free spans overlap or are unsorted: %v then %v", *prev, f)
	}
	for _, b := range busy {
		if b.Kind != dc.KindOutOfHours && spanOverlaps(f, b) {
			t.Fatalf("free %v-%v overlaps busy %+v", f.Start, f.End, b)
		}
	}
	if err := c.CheckWindow(propDoor, f.Start, f.End); err != nil {
		t.Fatalf("free %v-%v is refused by CheckWindow: %v", f.Start, f.End, err)
	}
}

// checkMaximal asserts that no whole granule inside [from, to) that is open, unclosed and
// unbooked is missing from the free list.
func checkMaximal(t *rapid.T, c *dc.DockCalendar, free, appts []dc.Span, from, to time.Time) {
	g := c.Settings().Granularity()
	epoch := time.Unix(0, 0).UTC()
	for s := epoch.Add(from.Sub(epoch) / g * g); s.Before(to); s = s.Add(g) {
		cell := dc.Span{Start: s, End: s.Add(g)}
		if cell.Start.Before(from) || cell.End.After(to) {
			continue
		}
		blocked := c.CheckWindow(propDoor, cell.Start, cell.End) != nil
		for _, a := range appts {
			blocked = blocked || spanOverlaps(cell, a)
		}
		covered := false
		for _, f := range free {
			covered = covered || (!f.Start.After(cell.Start) && !f.End.Before(cell.End))
		}
		if !blocked && !covered {
			t.Fatalf("granule %v-%v is open and unbooked but not offered as free: %v", cell.Start, cell.End, free)
		}
	}
}

// TestAvailabilityProp checks the free windows of a door against independent oracles: they
// lie inside the asked range, are sorted, disjoint, on the slot grid and at least as long
// as asked; none touches a busy span; each is a window CheckWindow accepts; and no granule
// that is open, unclosed and unbooked is left out (maximality). The busy list is sorted.
func TestAvailabilityProp(t *testing.T) {
	rapid.Check(t, func(t *rapid.T) {
		c := drawCalendar(t)
		from := propMonday.Add(time.Duration(rapid.IntRange(0, 4*24*4).Draw(t, "from")) * 15 * time.Minute)
		to := from.Add(time.Duration(rapid.IntRange(1, 3*24*4).Draw(t, "len")) * 15 * time.Minute)
		appts := drawSpans(t, from)
		minLen := time.Duration(rapid.SampledFrom([]int{0, 15, 60}).Draw(t, "min")) * time.Minute
		free, busy := c.Availability(propDoor, from, to, appts, minLen)

		if !sort.SliceIsSorted(busy, func(i, j int) bool { return busy[i].Start.Before(busy[j].Start) }) {
			t.Fatalf("busy spans are not sorted: %v", busy)
		}
		for i := range free {
			var prev *dc.Span
			if i > 0 {
				prev = &free[i-1]
			}
			checkFreeSpan(t, c, free[i], prev, busy, from, to, minLen)
		}
		if minLen <= c.Settings().Granularity() {
			checkMaximal(t, c, free, appts, from, to)
		}
	})
}
