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

// closureModel is the oracle of the closure lifecycle of one door.
type closureModel struct {
	c       *dc.DockCalendar
	closure map[string][2]time.Time
	lifted  map[string]bool
	active  []dc.Booking
	version int64
	n       int
}

func (m *closureModel) ids() []string {
	out := make([]string, 0, len(m.closure))
	for id := range m.closure {
		out = append(out, id)
	}
	sort.Strings(out)
	return out
}

func (m *closureModel) lift(t *rapid.T) {
	if len(m.closure) == 0 {
		return
	}
	id := rapid.SampledFrom(m.ids()).Draw(t, "liftID")
	_, _, err := m.c.LiftClosure(id, propMonday)
	if m.lifted[id] {
		if !errors.Is(err, dc.ErrClosureAlreadyLifted) {
			t.Fatalf("lift twice: %v", err)
		}
		return
	}
	if err != nil {
		t.Fatalf("lift: %v", err)
	}
	m.lifted[id] = true
	m.version++
}

func (m *closureModel) schedule(t *rapid.T) {
	m.n++
	id := fmt.Sprintf("clo-%08x-e89b-12d3-a456-426614174001", m.n)
	from := propMonday.Add(time.Duration(rapid.IntRange(0, 5*24*2).Draw(t, "from")) * 30 * time.Minute)
	to := from.Add(time.Duration(rapid.IntRange(1, 12).Draw(t, "len")) * 30 * time.Minute)
	overlapsClosure := false
	for k, span := range m.closure {
		overlapsClosure = overlapsClosure || (!m.lifted[k] && span[0].Before(to) && from.Before(span[1]))
	}
	overlapsBooking := m.active[0].Start.Before(to) && from.Before(m.active[0].End)
	_, _, err := m.c.ScheduleClosure(id, string(propDoor), from, to, "x", m.active, propMonday)
	var conflict *dc.ConflictError
	switch {
	case overlapsClosure:
		if !errors.Is(err, dc.ErrOverlappingClosure) {
			t.Fatalf("overlapping closure: %v", err)
		}
	case overlapsBooking:
		if !errors.Is(err, dc.ErrClosureConflictsWithAppointments) || !errors.As(err, &conflict) || len(conflict.AppointmentIDs) != 1 || conflict.AppointmentIDs[0] != "appt-1" {
			t.Fatalf("closure over a booking: %v", err)
		}
	default:
		if err != nil {
			t.Fatalf("closure: %v", err)
		}
		m.closure[id] = [2]time.Time{from, to}
		m.version++
	}
}

func (m *closureModel) check(t *rapid.T) {
	if m.c.Version() != m.version {
		t.Fatalf("version %d, model %d", m.c.Version(), m.version)
	}
	probe := propMonday.Add(time.Duration(rapid.IntRange(0, 5*24*2).Draw(t, "probe")) * 30 * time.Minute)
	shut := false
	for id, span := range m.closure {
		shut = shut || (!m.lifted[id] && span[0].Before(probe.Add(30*time.Minute)) && probe.Before(span[1]))
	}
	if err := m.c.CheckWindow(propDoor, probe, probe.Add(30*time.Minute)); shut != errors.Is(err, dc.ErrDoorUnavailable) || (!shut && err != nil) {
		t.Fatalf("CheckWindow(%v) = %v, a scheduled closure covers it: %v", probe, err, shut)
	}
}

// TestClosureLifecycleProp: closures of one door never overlap while scheduled; a closure
// that covers an active booking is refused with the booking ids; a lifted closure frees the
// door again and cannot be lifted twice; the version moves by one per accepted change; and
// CheckWindow refuses a window exactly while a scheduled closure covers it.
func TestClosureLifecycleProp(t *testing.T) {
	rapid.Check(t, func(t *rapid.T) {
		c, err := dc.New("WH1")
		if err != nil {
			t.Fatal(err)
		}
		m := &closureModel{
			c: c, closure: map[string][2]time.Time{}, lifted: map[string]bool{},
			active: []dc.Booking{{AppointmentID: "appt-1", Door: propDoor, Start: propMonday.Add(40 * time.Hour), End: propMonday.Add(42 * time.Hour)}},
		}
		actions := []func(*rapid.T){m.schedule, m.schedule, m.lift}
		for i, n := 0, rapid.IntRange(3, 40).Draw(t, "steps"); i < n; i++ { // t.Repeat stops after a handful of steps
			rapid.SampledFrom(actions).Draw(t, "action")(t)
			m.check(t)
		}
	})
}
