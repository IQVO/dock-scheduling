package dockbriefing_test

import (
	"testing"
	"time"

	"github.com/claudioed/dock-scheduling/internal/domain/dockbriefing"
)

var day = time.Date(2030, 1, 7, 0, 0, 0, 0, time.UTC)

func hm(h, m int) time.Time {
	return day.Add(time.Duration(h)*time.Hour + time.Duration(m)*time.Minute)
}

func span(h1, m1, h2, m2 int) dockbriefing.Span {
	return dockbriefing.Span{Start: hm(h1, m1), End: hm(h2, m2)}
}

func doors(closed ...[]dockbriefing.Span) []dockbriefing.Door {
	out := make([]dockbriefing.Door, len(closed))
	for i, c := range closed {
		out[i] = dockbriefing.Door{Code: "D", Closed: c}
	}
	return out
}

func render(hours []dockbriefing.Hour) []string {
	out := make([]string, len(hours))
	for i, h := range hours {
		out[i] = h.Start.Format("15:04") + "-" + h.End.Format("15:04") + " " + string(rune('0'+h.Appointments)) + ">" + string(rune('0'+h.OpenDoors))
	}
	return out
}

func eq(t *testing.T, got []dockbriefing.Hour, want ...string) {
	t.Helper()
	g := render(got)
	if len(g) != len(want) {
		t.Fatalf("hours = %v, want %v", g, want)
	}
	for i := range g {
		if g[i] != want[i] {
			t.Fatalf("hours = %v, want %v", g, want)
		}
	}
}

func TestNoDoorClosedMeansNoHourIsOverbookedWhileTheVisitsFit(t *testing.T) {
	d := doors(nil, nil)
	eq(t, dockbriefing.Overbooked(hm(0, 0), hm(24, 0), d, []dockbriefing.Span{span(8, 0, 10, 0), span(9, 0, 11, 0)}))
}

func TestAnHourWithMoreVisitsThanOpenDoorsIsListedWithBothCounts(t *testing.T) {
	d := doors(nil, []dockbriefing.Span{span(9, 0, 12, 0)})
	visits := []dockbriefing.Span{span(8, 0, 10, 0), span(9, 30, 10, 30), span(11, 0, 12, 0)}
	// 08-09: one visit, two open doors; 09-10: two visits, one open door; 10-11: one visit (the 09:30-10:30 one), one open door;
	// 11-12: one visit, one open door.
	eq(t, dockbriefing.Overbooked(hm(8, 0), hm(13, 0), d, visits), "09:00-10:00 2>1")
}

func TestAVisitCountsInEveryHourItOverlapsAndOnlyThoseHours(t *testing.T) {
	d := doors(nil)
	visits := []dockbriefing.Span{span(8, 30, 9, 30), span(9, 0, 10, 0)}
	// one door: 08-09 has one visit (08:30), 09-10 has two (09:00 starts, 08:30 ends 09:30), 10-11 none: a visit ending at 10:00 does not touch 10-11.
	eq(t, dockbriefing.Overbooked(hm(8, 0), hm(11, 0), d, visits), "09:00-10:00 2>1")
}

func TestVisitsOnEitherSideOfAnHourDoNotCountInIt(t *testing.T) {
	d := doors(nil)
	// 08:00-09:00 ends where the hour 09-10 starts; 10:00-11:00 starts where it ends.
	visits := []dockbriefing.Span{span(8, 0, 9, 0), span(10, 0, 11, 0), span(9, 0, 10, 0)}
	eq(t, dockbriefing.Overbooked(hm(9, 0), hm(10, 0), d, visits))
}

func TestADoorClosedForAnyPartOfTheHourIsNotOpenForIt(t *testing.T) {
	d := doors([]dockbriefing.Span{span(9, 45, 10, 0)}, nil)
	visits := []dockbriefing.Span{span(9, 0, 10, 0), span(9, 0, 9, 30)}
	eq(t, dockbriefing.Overbooked(hm(9, 0), hm(10, 0), d, visits), "09:00-10:00 2>1")
	// A closure that ends where the hour starts, or starts where it ends, closes nothing in it.
	d = doors([]dockbriefing.Span{span(8, 0, 9, 0), span(10, 0, 11, 0)}, nil)
	eq(t, dockbriefing.Overbooked(hm(9, 0), hm(10, 0), d, visits))
}

func TestNoDoorsAtAllOverbooksEveryHourThatHasAVisit(t *testing.T) {
	eq(t, dockbriefing.Overbooked(hm(8, 0), hm(11, 0), nil, []dockbriefing.Span{span(9, 0, 10, 0)}), "09:00-10:00 1>0")
	eq(t, dockbriefing.Overbooked(hm(8, 0), hm(11, 0), nil, nil))
}

func TestTheLastHourIsCutAtTheEndOfTheRangeAndTheRangeEndIsExclusive(t *testing.T) {
	d := doors(nil)
	visits := []dockbriefing.Span{span(9, 0, 10, 0), span(9, 10, 9, 50)}
	got := dockbriefing.Overbooked(hm(8, 0), hm(9, 30), d, visits)
	eq(t, got, "09:00-09:30 2>1")
	if got[0].End != hm(9, 30) {
		t.Fatalf("the last hour ends at the end of the range: %v", got[0].End)
	}
	// A range ending exactly on an hour boundary has no empty extra hour.
	eq(t, dockbriefing.Overbooked(hm(8, 0), hm(9, 0), d, visits))
}

func TestAnEmptyRangeHasNoHours(t *testing.T) {
	eq(t, dockbriefing.Overbooked(hm(9, 0), hm(9, 0), nil, []dockbriefing.Span{span(8, 0, 10, 0)}))
}

func TestHoursAreListedInOrderFromTheStartOfTheRange(t *testing.T) {
	visits := []dockbriefing.Span{span(8, 15, 11, 0), span(8, 20, 11, 0)}
	eq(t, dockbriefing.Overbooked(hm(8, 15), hm(11, 15), doors(nil), visits), "08:15-09:15 2>1", "09:15-10:15 2>1", "10:15-11:15 2>1")
}
