package dockcalendar_test

import (
	"errors"
	"fmt"
	"reflect"
	"testing"
	"time"

	"pgregory.net/rapid"

	dc "github.com/claudioed/dock-scheduling/internal/domain/dockcalendar"
	"github.com/claudioed/dock-scheduling/internal/domain/shared"
)

// calRow is the model of one operating-hours row: a door ("" = site default), a weekday
// and [opens, closes) in whole hours of the UTC day (closes 24 = midnight).
type calRow struct {
	door          string
	day           time.Weekday
	opens, closes int
}

// calClosure is the model of one closure.
type calClosure struct {
	id, door string
	from, to time.Time
	lifted   bool
}

// The booking pool: active appointments a command may be told about (Mon..Wed of the
// model week; appt-2 crosses midnight).
var calPool = []dc.Booking{
	{AppointmentID: "appt-1", Door: "D1", Start: propMonday.Add(10 * time.Hour), End: propMonday.Add(12 * time.Hour)},
	{AppointmentID: "appt-2", Door: "D2", Start: propMonday.Add(46 * time.Hour), End: propMonday.Add(49 * time.Hour)},
	{AppointmentID: "appt-3", Door: "D1", Start: propMonday.Add(54 * time.Hour), End: propMonday.Add(55 * time.Hour)},
}

var calDays = map[time.Weekday]dc.Weekday{
	time.Monday: dc.Mon, time.Tuesday: dc.Tue, time.Wednesday: dc.Wed, time.Thursday: dc.Thu, time.Friday: dc.Fri, time.Saturday: dc.Sat, time.Sunday: dc.Sun,
}

// calSettings are drawn settings with their validity written out from the documented ranges.
var calSettings = []struct {
	s     dc.Settings
	valid bool
}{
	{dc.Settings{MaxWindowMinutes: 240, SlotGranularityMinutes: 15, ArrivalToleranceMinutes: 15, NoShowGraceMinutes: 60}, true},
	{dc.Settings{MaxWindowMinutes: 1, SlotGranularityMinutes: 240, ArrivalToleranceMinutes: 240, NoShowGraceMinutes: 1440}, true},
	{dc.Settings{MaxWindowMinutes: 120, SlotGranularityMinutes: 30, LateArrivalGraceMinutes: 30, NoShowAfterMinutes: 30}, true},
	{dc.Settings{MaxWindowMinutes: 120, SlotGranularityMinutes: 30, LateArrivalGraceMinutes: 1440}, true},
	{dc.Settings{MaxWindowMinutes: 0, SlotGranularityMinutes: 15}, false},
	{dc.Settings{MaxWindowMinutes: 241, SlotGranularityMinutes: 15}, false},
	{dc.Settings{MaxWindowMinutes: 60, SlotGranularityMinutes: 0}, false},
	{dc.Settings{MaxWindowMinutes: 60, SlotGranularityMinutes: 15, ArrivalToleranceMinutes: -1}, false},
	{dc.Settings{MaxWindowMinutes: 60, SlotGranularityMinutes: 15, NoShowGraceMinutes: 1441}, false},
	{dc.Settings{MaxWindowMinutes: 60, SlotGranularityMinutes: 15, LateArrivalGraceMinutes: 30, NoShowAfterMinutes: 29}, false},
	{dc.Settings{MaxWindowMinutes: 60, SlotGranularityMinutes: 15, NoShowAfterMinutes: 10}, false},
}

type calCoverage struct{ actions map[string]int }

// calHarness drives one DockCalendar against a model of maps and lists: the settings, the
// declared rows, the closures, the version. Whether a window is open is the model's own
// granule-by-granule scan of the rows, not the calendar's span arithmetic.
type calHarness struct {
	c        *dc.DockCalendar
	cov      *calCoverage
	settings dc.Settings
	rows     []calRow
	closures []calClosure
	version  int64
	nextID   int
	now      time.Time
}

func (h *calHarness) hit(a string) { h.cov.actions[a]++ }

func (h *calHarness) tick() time.Time {
	h.now = h.now.Add(time.Minute)
	return h.now
}

// openAt says whether the door is open at instant x: its own rows when it has any, else
// the site rows; no row at all is open 24x7.
func (h *calHarness) openAt(door string, x time.Time) bool {
	own, open, ruled := false, false, false
	for _, r := range h.rows {
		own = own || r.door == door
	}
	for _, r := range h.rows {
		if (own && r.door != door) || (!own && r.door != "") {
			continue
		}
		ruled = true
		minute := x.Hour()*60 + x.Minute()
		open = open || (x.Weekday() == r.day && minute >= r.opens*60 && minute < r.closes*60)
	}
	return !ruled || open
}

// inHours says whether every 15 minute granule of [from, to) is open (the model's windows
// are on the 15 minute grid).
func (h *calHarness) inHours(door string, from, to time.Time) bool {
	for x := from; x.Before(to); x = x.Add(15 * time.Minute) {
		if !h.openAt(door, x) {
			return false
		}
	}
	return true
}

func (h *calHarness) closedBy(door string, from, to time.Time) bool {
	for _, k := range h.closures {
		if !k.lifted && k.door == door && k.from.Before(to) && from.Before(k.to) {
			return true
		}
	}
	return false
}

func drawActive(t *rapid.T) []dc.Booking {
	var out []dc.Booking
	for i, b := range calPool {
		if rapid.Bool().Draw(t, fmt.Sprintf("active%d", i)) {
			out = append(out, b)
		}
	}
	return out
}

func (h *calHarness) unchanged(t *rapid.T, what string, before dc.Snapshot, evs []dc.Event) {
	if len(evs) != 0 {
		t.Fatalf("%s: a refused command raised %d events", what, len(evs))
	}
	if after := h.c.Snapshot(); !reflect.DeepEqual(before, after) {
		t.Fatalf("%s: a refused command changed the calendar\nbefore %+v\nafter  %+v", what, before, after)
	}
}

func (h *calHarness) event(t *rapid.T, what string, evs []dc.Event, name string, at time.Time) dc.Event {
	if len(evs) != 1 || evs[0].EventName() != name || evs[0].SiteID() != "WH1" || evs[0].CalendarVersion() != h.version || !evs[0].OccurredAt().Equal(at) {
		t.Fatalf("%s: events %+v, want one %s for WH1 at version %d at %v", what, evs, name, h.version, at)
	}
	return evs[0]
}

func wantConflict(t *rapid.T, what string, err, sentinel error, ids []string) {
	var ce *dc.ConflictError
	if !errors.Is(err, sentinel) || !errors.As(err, &ce) || !reflect.DeepEqual(ce.AppointmentIDs, ids) {
		t.Fatalf("%s: %v, want %v listing %v", what, err, sentinel, ids)
	}
}

func (h *calHarness) DeclareSettings(t *rapid.T) {
	pick := rapid.SampledFrom(calSettings).Draw(t, "settings")
	before := h.c.Snapshot()
	err := h.c.DeclareSettings(pick.s)
	if !pick.valid {
		h.hit("settings-refused")
		if !errors.Is(err, dc.ErrInvalidSettings) {
			t.Fatalf("settings %+v: %v, want ErrInvalidSettings", pick.s, err)
		}
		h.unchanged(t, "settings", before, nil)
		return
	}
	h.hit("settings")
	if err != nil {
		t.Fatalf("settings %+v: %v", pick.s, err)
	}
	h.settings, h.version = pick.s, h.version+1
}

func drawCalRow(t *rapid.T) calRow {
	opens := rapid.IntRange(0, 23).Draw(t, "opensH")
	return calRow{
		door:   rapid.SampledFrom([]string{"", "", "D1", "D2"}).Draw(t, "rowDoor"),
		day:    rapid.SampledFrom([]time.Weekday{time.Monday, time.Tuesday, time.Wednesday, time.Sunday}).Draw(t, "rowDay"),
		opens:  opens,
		closes: rapid.IntRange(opens+1, 24).Draw(t, "closesH"),
	}
}

func buildRow(t *rapid.T, r calRow) dc.OperatingHours {
	o, err := dc.NewOperatingHours(r.door, calDays[r.day], propClock(r.opens*60), propClock(r.closes*60), "UTC")
	if err != nil {
		t.Fatalf("row %+v: %v", r, err)
	}
	return o
}

func (h *calHarness) DeclareOperatingHours(t *rapid.T) {
	var rows []calRow
	var built []dc.OperatingHours
	dup := false
	seen := map[string]bool{}
	for i, n := 0, rapid.IntRange(0, 4).Draw(t, "rows"); i < n; i++ {
		r := drawCalRow(t)
		key := r.door + "/" + r.day.String()
		dup, seen[key] = dup || seen[key], true
		rows, built = append(rows, r), append(built, buildRow(t, r))
	}
	zero := rapid.IntRange(0, 9).Draw(t, "zeroRow") == 0
	if zero {
		built = append(built, dc.OperatingHours{})
	}
	active := drawActive(t)
	candidate := &calHarness{rows: rows}
	var stranded []string
	for _, b := range active {
		if !candidate.inHours(string(b.Door), b.Start, b.End) {
			stranded = append(stranded, b.AppointmentID)
		}
	}
	before, now := h.c.Snapshot(), h.tick()
	evs, err := h.c.DeclareOperatingHours(built, active, now)
	switch {
	case dup || zero:
		h.hit("hours-invalid")
		if !errors.Is(err, dc.ErrInvalidOperatingHours) {
			t.Fatalf("hours %+v (dup %v zero %v): %v", rows, dup, zero, err)
		}
		h.unchanged(t, "hours-invalid", before, evs)
	case len(stranded) > 0:
		h.hit("hours-stranding")
		wantConflict(t, "hours", err, dc.ErrHoursConflictWithAppointments, stranded)
		h.unchanged(t, "hours-stranding", before, evs)
	default:
		h.hit("hours")
		if err != nil {
			t.Fatalf("hours %+v: %v", rows, err)
		}
		h.rows, h.version = rows, h.version+1
		e := h.event(t, "hours", evs, "DoorOperatingHoursDeclared", now)
		if d, ok := e.(dc.OperatingHoursDeclared); !ok || !reflect.DeepEqual(d.Rows, h.c.OperatingHours()) || len(d.Rows) != len(rows) {
			t.Fatalf("hours event %+v, want the %d declared rows", e, len(rows))
		}
	}
}

// calClosureCmd is one drawn ScheduleClosure command.
type calClosureCmd struct {
	id, door, reason string
	from, to         time.Time
}

func (c calClosureCmd) invalid() bool {
	return c.door == "bad door" || c.id == "clo-not-a-uuid" || !c.to.After(c.from) || c.reason != "maintenance"
}

// drawClosure draws a closure, often near an existing closure or booking so overlaps are
// common, sometimes with a bad door, id, span or reason.
func (h *calHarness) drawClosure(t *rapid.T) calClosureCmd {
	h.nextID++
	c := calClosureCmd{id: fmt.Sprintf("clo-%08x-e89b-12d3-a456-426614174001", h.nextID)}
	c.door = rapid.SampledFrom([]string{"D1", "D1", "D2", "D2", "bad door"}).Draw(t, "closeDoor")
	c.from = propMonday.Add(time.Duration(rapid.IntRange(0, 2*24*2+12).Draw(t, "closeFrom")) * 30 * time.Minute)
	switch anchor := rapid.IntRange(0, 2).Draw(t, "anchor"); {
	case anchor == 1 && len(h.closures) > 0:
		k := rapid.SampledFrom(h.closures).Draw(t, "nearClosure")
		c.from, c.door = k.from.Add(time.Duration(rapid.IntRange(-2, 2).Draw(t, "nudge"))*30*time.Minute), k.door
	case anchor == 2:
		b := rapid.SampledFrom(calPool).Draw(t, "nearBooking")
		c.from, c.door = b.Start.Add(time.Duration(rapid.IntRange(-2, 2).Draw(t, "nudge"))*30*time.Minute), string(b.Door)
	}
	c.to = c.from.Add(time.Duration(rapid.IntRange(-1, 12).Draw(t, "closeLen")) * 30 * time.Minute)
	c.reason = rapid.SampledFrom([]string{"maintenance", "maintenance", "maintenance", "maintenance", "maintenance", "", "  ", "bad\x01"}).Draw(t, "closeReason")
	if rapid.IntRange(0, 15).Draw(t, "badID") == 0 {
		c.id = "clo-not-a-uuid"
	}
	return c
}

func conflictsOf(c calClosureCmd, active []dc.Booking) []string {
	var out []string
	for _, b := range active {
		if string(b.Door) == c.door && b.Start.Before(c.to) && c.from.Before(b.End) {
			out = append(out, b.AppointmentID)
		}
	}
	return out
}

func (h *calHarness) ScheduleClosure(t *rapid.T) {
	c := h.drawClosure(t)
	active := drawActive(t)
	conflicting := conflictsOf(c, active)
	before, now := h.c.Snapshot(), h.tick()
	k, evs, err := h.c.ScheduleClosure(c.id, c.door, c.from, c.to, c.reason, active, now)
	switch {
	case c.invalid():
		h.hit("closure-invalid")
		if !errors.Is(err, dc.ErrInvalidClosure) {
			t.Fatalf("closure %+v: %v, want ErrInvalidClosure", c, err)
		}
		h.unchanged(t, "closure-invalid", before, evs)
	case h.closedBy(c.door, c.from, c.to):
		h.hit("closure-overlapping")
		if !errors.Is(err, dc.ErrOverlappingClosure) {
			t.Fatalf("overlapping closure: %v", err)
		}
		h.unchanged(t, "closure-overlapping", before, evs)
	case len(conflicting) > 0:
		h.hit("closure-over-booking")
		wantConflict(t, "closure", err, dc.ErrClosureConflictsWithAppointments, conflicting)
		h.unchanged(t, "closure-over-booking", before, evs)
	default:
		h.hit("closure")
		if err != nil {
			t.Fatalf("closure: %v", err)
		}
		h.closures, h.version = append(h.closures, calClosure{id: c.id, door: c.door, from: c.from, to: c.to}), h.version+1
		want := dc.Closure{ID: c.id, Door: shared.DoorCode(c.door), From: c.from, To: c.to, Reason: c.reason}
		e := h.event(t, "closure", evs, "DoorClosureScheduled", now)
		if s, ok := e.(dc.ClosureScheduled); !ok || s.Closure != want || k != want {
			t.Fatalf("closure returned %+v event %+v, want %+v", k, e, want)
		}
	}
}

func (h *calHarness) LiftClosure(t *rapid.T) {
	ids := []string{"clo-00000000-0000-0000-0000-000000000000"} // never scheduled
	for _, k := range h.closures {
		ids = append(ids, k.id)
	}
	id := rapid.SampledFrom(ids).Draw(t, "liftID")
	idx := -1
	for i, k := range h.closures {
		if k.id == id {
			idx = i
		}
	}
	before, now := h.c.Snapshot(), h.tick()
	k, evs, err := h.c.LiftClosure(id, now)
	switch {
	case idx < 0:
		h.hit("lift-unknown")
		if !errors.Is(err, dc.ErrUnknownClosure) {
			t.Fatalf("lift an unknown closure: %v", err)
		}
		h.unchanged(t, "lift-unknown", before, evs)
	case h.closures[idx].lifted:
		h.hit("lift-twice")
		if !errors.Is(err, dc.ErrClosureAlreadyLifted) {
			t.Fatalf("lift twice: %v", err)
		}
		h.unchanged(t, "lift-twice", before, evs)
	default:
		h.hit("lift")
		if err != nil {
			t.Fatalf("lift: %v", err)
		}
		h.closures[idx].lifted, h.version = true, h.version+1
		m := h.closures[idx]
		want := dc.Closure{ID: m.id, Door: shared.DoorCode(m.door), From: m.from, To: m.to, Reason: "maintenance", Lifted: true}
		e := h.event(t, "lift", evs, "DoorClosureLifted", now)
		if l, ok := e.(dc.ClosureLifted); !ok || l.Closure != want || k != want {
			t.Fatalf("lift returned %+v event %+v, want %+v", k, e, want)
		}
	}
}

// CheckWindow is the observe command: refused exactly when a scheduled closure of the door
// overlaps the window or some granule of it is outside the door's hours.
func (h *calHarness) CheckWindow(t *rapid.T) {
	door := rapid.SampledFrom([]string{"D1", "D2", "D3"}).Draw(t, "probeDoor")
	from := propMonday.Add(time.Duration(rapid.IntRange(0, 4*24*4).Draw(t, "probeFrom")) * 15 * time.Minute)
	to := from.Add(time.Duration(rapid.IntRange(1, 16).Draw(t, "probeLen")) * 15 * time.Minute)
	shut := h.closedBy(door, from, to) || !h.inHours(door, from, to)
	err := h.c.CheckWindow(shared.DoorCode(door), from, to)
	if shut {
		h.hit("check-unavailable")
		if !errors.Is(err, dc.ErrDoorUnavailable) {
			t.Fatalf("CheckWindow %s %v..%v = %v, want ErrDoorUnavailable (rows %+v closures %+v)", door, from, to, err, h.rows, h.closures)
		}
		return
	}
	h.hit("check-open")
	if err != nil {
		t.Fatalf("CheckWindow %s %v..%v = %v, want open (rows %+v closures %+v)", door, from, to, err, h.rows, h.closures)
	}
}

// check is the invariant: the calendar reads as the model, scheduled closures of one door
// never overlap, and Restore(Snapshot()) rebuilds the same calendar.
func (h *calHarness) check(t *rapid.T) {
	c := h.c
	if c.Version() != h.version || c.Settings() != h.settings || len(c.OperatingHours()) != len(h.rows) || len(c.Closures()) != len(h.closures) {
		t.Fatalf("calendar v%d %+v %d rows %d closures, model v%d %+v %d rows %d closures",
			c.Version(), c.Settings(), len(c.OperatingHours()), len(c.Closures()), h.version, h.settings, len(h.rows), len(h.closures))
	}
	for i, k := range c.Closures() {
		m := h.closures[i]
		if k.ID != m.id || string(k.Door) != m.door || !k.From.Equal(m.from) || !k.To.Equal(m.to) || k.Lifted != m.lifted {
			t.Fatalf("closure %d %+v, model %+v", i, k, m)
		}
	}
	snap := c.Snapshot()
	back, err := dc.Restore(snap)
	if err != nil {
		t.Fatalf("Restore(Snapshot()) of a reachable calendar: %v\n%+v", err, snap)
	}
	if !reflect.DeepEqual(snap, back.Snapshot()) {
		t.Fatalf("snapshot round trip changed the calendar\nbefore %+v\nafter  %+v", snap, back.Snapshot())
	}
}

func runCalendarModel(t *testing.T, cov *calCoverage) {
	rapid.Check(t, func(t *rapid.T) {
		c, err := dc.New("WH1")
		if err != nil {
			t.Fatal(err)
		}
		h := &calHarness{c: c, cov: cov, settings: dc.DefaultSettings(), now: propMonday}
		h.check(t)
		t.Repeat(map[string]func(*rapid.T){
			"DeclareSettings": h.DeclareSettings, "DeclareOperatingHours": h.DeclareOperatingHours, "ScheduleClosure": h.ScheduleClosure,
			"LiftClosure": h.LiftClosure, "CheckWindow": h.CheckWindow, "": h.check,
		})
	})
}

// TestDockCalendarModelProp: every command of the DockCalendar (DeclareSettings,
// DeclareOperatingHours, ScheduleClosure, LiftClosure and the CheckWindow observation),
// legal and illegal, is checked against an independent model: the error (errors.Is, and
// the exact appointment ids of a ConflictError), the one event of an accepted change
// (name, site, version after the change, instant, payload), a refused command changes
// nothing and raises nothing, the version moves by one per accepted change, and every
// reachable calendar survives Snapshot and Restore.
func TestDockCalendarModelProp(t *testing.T) {
	runCalendarModel(t, &calCoverage{actions: map[string]int{}})
}

// TestDockCalendarModelPropCoverage: the generators run every command outcome.
func TestDockCalendarModelPropCoverage(t *testing.T) {
	cov := &calCoverage{actions: map[string]int{}}
	runCalendarModel(t, cov)
	for _, a := range []string{
		"settings", "settings-refused", "hours", "hours-invalid", "hours-stranding", "closure", "closure-invalid",
		"closure-overlapping", "closure-over-booking", "lift", "lift-unknown", "lift-twice", "check-open", "check-unavailable",
	} {
		if cov.actions[a] == 0 {
			t.Errorf("command outcome %q never ran: %v", a, cov.actions)
		}
	}
}
