package dockappointment_test

import (
	"errors"
	"fmt"
	"testing"
	"time"

	"pgregory.net/rapid"

	da "github.com/claudioed/dock-scheduling/internal/domain/dockappointment"
)

func drawInstant(t *rapid.T, label string) time.Time {
	return propBase.Add(time.Duration(rapid.IntRange(0, 96).Draw(t, label)) * 15 * time.Minute)
}

func mustPropWindow(t *rapid.T, start, end time.Time) da.Window {
	w, err := da.NewWindow(start, end, da.Rules{})
	if err != nil {
		t.Fatalf("NewWindow(%v, %v): %v", start, end, err)
	}
	return w
}

// TestWindowOverlapProp: windows are half-open, so overlap is symmetric, a window overlaps
// itself, and two windows that only touch ([a,b) and [b,c)) never overlap.
func TestWindowOverlapProp(t *testing.T) {
	rapid.Check(t, func(t *rapid.T) {
		a0 := drawInstant(t, "a0")
		a1 := a0.Add(time.Duration(rapid.IntRange(1, 16).Draw(t, "aLen")) * 15 * time.Minute)
		b0 := drawInstant(t, "b0")
		b1 := b0.Add(time.Duration(rapid.IntRange(1, 16).Draw(t, "bLen")) * 15 * time.Minute)
		a, b := mustPropWindow(t, a0, a1), mustPropWindow(t, b0, b1)
		if a.Overlaps(b) != b.Overlaps(a) {
			t.Fatalf("overlap is not symmetric for %v-%v and %v-%v", a0, a1, b0, b1)
		}
		if !a.Overlaps(a) {
			t.Fatalf("%v-%v does not overlap itself", a0, a1)
		}
		// Independent oracle: they share an instant iff the later start is before the earlier end.
		later, earlier := a0, a1
		if b0.After(a0) {
			later = b0
		}
		if b1.Before(a1) {
			earlier = b1
		}
		if want := later.Before(earlier); a.Overlaps(b) != want {
			t.Fatalf("Overlaps(%v-%v, %v-%v) = %v, want %v", a0, a1, b0, b1, a.Overlaps(b), want)
		}
		next := mustPropWindow(t, a1, a1.Add(time.Hour))
		if a.Overlaps(next) || next.Overlaps(a) {
			t.Fatalf("touching windows %v-%v and %v-%v must not overlap", a0, a1, next.Start(), next.End())
		}
	})
}

// TestNewWindowRulesProp: NewWindow accepts exactly the windows that end after they start,
// last at most min(site max, the 4 hour hard cap) and sit on the slot grid, and normalises
// to UTC.
func TestNewWindowRulesProp(t *testing.T) {
	rapid.Check(t, func(t *rapid.T) {
		r := da.Rules{
			MaxWindow:   time.Duration(rapid.IntRange(0, 600).Draw(t, "maxMin")) * time.Minute,
			Granularity: time.Duration(rapid.SampledFrom([]int{0, 1, 5, 15, 30}).Draw(t, "granMin")) * time.Minute,
		}
		sec := rapid.IntRange(0, 59).Draw(t, "sec")
		start := propBase.Add(time.Duration(rapid.IntRange(0, 120).Draw(t, "startMin"))*time.Minute + time.Duration(sec)*time.Second)
		end := start.Add(time.Duration(rapid.IntRange(-30, 300).Draw(t, "lenMin")) * time.Minute)
		loc := time.FixedZone("x", rapid.IntRange(-12, 12).Draw(t, "zoneH")*3600)

		ceiling := 4 * time.Hour
		if r.MaxWindow > 0 && r.MaxWindow < ceiling {
			ceiling = r.MaxWindow
		}
		wantOK := end.After(start) && end.Sub(start) <= ceiling
		if g := int64(r.Granularity / time.Second); g > 0 {
			wantOK = wantOK && start.Unix()%g == 0 && end.Unix()%g == 0
		}
		w, err := da.NewWindow(start.In(loc), end.In(loc), r)
		if wantOK != (err == nil) {
			t.Fatalf("NewWindow(%v, %v, %+v) err=%v, want ok=%v", start, end, r, err, wantOK)
		}
		if err != nil {
			if !errors.Is(err, da.ErrInvalidWindow) {
				t.Fatalf("refusal %v is not ErrInvalidWindow", err)
			}
			return
		}
		if w.Start().Location() != time.UTC || w.End().Location() != time.UTC || !w.Start().Equal(start) || !w.End().Equal(end) {
			t.Fatalf("window %v-%v is not the UTC form of %v-%v", w.Start(), w.End(), start, end)
		}
	})
}

// TestClassifyProp: the arrival status is EARLY before start-tolerance, LATE after
// start+tolerance and ON_TIME on the closed band between, and it is monotone in the arrival.
func TestClassifyProp(t *testing.T) {
	rapid.Check(t, func(t *rapid.T) {
		start := drawInstant(t, "start")
		w := mustPropWindow(t, start, start.Add(time.Hour))
		tol := time.Duration(rapid.IntRange(0, 120).Draw(t, "tolMin")) * time.Minute
		at := start.Add(time.Duration(rapid.IntRange(-300, 300).Draw(t, "offMin")) * time.Minute)
		rank := map[da.ArrivalStatus]int{da.Early: 0, da.OnTime: 1, da.Late: 2}
		got := da.Classify(w, tol, at)
		switch off := at.Sub(start); {
		case off < -tol && got != da.Early, off > tol && got != da.Late, off >= -tol && off <= tol && got != da.OnTime:
			t.Fatalf("Classify(offset %v, tolerance %v) = %s", off, tol, got)
		}
		if later := da.Classify(w, tol, at.Add(time.Duration(rapid.IntRange(0, 120).Draw(t, "moreMin"))*time.Minute)); rank[later] < rank[got] {
			t.Fatalf("a later arrival classified earlier: %s then %s", got, later)
		}
	})
}

func bookOn(t *rapid.T, id int, door string, state da.State, start time.Time, mins int) *da.DockAppointment {
	a, _, err := da.Book(da.BookParams{
		ID: fmt.Sprintf("appt-%08x-e89b-12d3-a456-426614174000", id), SiteID: "WH1", DoorCode: door, Direction: "INBOUND", Carrier: "ACME",
		WindowStart: start, WindowEnd: start.Add(time.Duration(mins) * time.Minute), ASNNumbers: []string{fmt.Sprintf("ASN-%d", id)}, Now: propBase,
	})
	if err != nil {
		t.Fatalf("book %d: %v", id, err)
	}
	if state == da.Cancelled {
		if _, err := a.Cancel(da.SiteRequest, propBase); err != nil {
			t.Fatal(err)
		}
	}
	return a
}

// TestCheckNoOverlapMatchesBruteForceProp: CheckNoOverlap refuses a candidate exactly when
// some OTHER active appointment on the same door shares an instant with it; cancelled
// appointments, other doors and the candidate itself never block.
func TestCheckNoOverlapMatchesBruteForceProp(t *testing.T) {
	rapid.Check(t, func(t *rapid.T) {
		doors := []string{"D-01", "D-02"}
		cand := bookOn(t, 1, rapid.SampledFrom(doors).Draw(t, "candDoor"), da.Booked, drawInstant(t, "cs"), 15*rapid.IntRange(1, 8).Draw(t, "cl"))
		n := rapid.IntRange(0, 6).Draw(t, "n")
		others := make([]*da.DockAppointment, 0, n+1)
		want := false
		for i := 0; i < n; i++ {
			state := rapid.SampledFrom([]da.State{da.Booked, da.Cancelled}).Draw(t, "state")
			o := bookOn(t, i+2, rapid.SampledFrom(doors).Draw(t, "door"), state, drawInstant(t, "os"), 15*rapid.IntRange(1, 8).Draw(t, "ol"))
			others = append(others, o)
			if state == da.Booked && o.DoorCode() == cand.DoorCode() && o.Window().Start().Before(cand.Window().End()) && cand.Window().Start().Before(o.Window().End()) {
				want = true
			}
		}
		others = append(others, cand) // the candidate itself is on its own door's list
		err := da.DoorSchedule{}.CheckNoOverlap(cand, others)
		if want != errors.Is(err, da.ErrDoorDoubleBooked) || (err != nil && !want) {
			t.Fatalf("CheckNoOverlap = %v, brute force says double booked = %v", err, want)
		}
	})
}

func propDistinct(xs []string) bool {
	seen := map[string]bool{}
	for _, x := range xs {
		if seen[x] {
			return false
		}
		seen[x] = true
	}
	return true
}

func propAllTokens(xs []string) bool {
	for _, x := range xs {
		if x != "A1" && x != "A2" {
			return false
		}
	}
	return true
}

// wantBookRefsOK is the oracle of the reference rules: only the tokens A1 and A2 are valid
// references; blank and control-character values are not.
func wantBookRefsOK(direction string, asns []string, cpt string, shipments []string) bool {
	if direction == "INBOUND" {
		return cpt == "" && len(shipments) == 0 && len(asns) > 0 && propAllTokens(asns) && propDistinct(asns)
	}
	return len(asns) == 0 && (cpt != "" || len(shipments) > 0) && (cpt == "" || propAllTokens([]string{cpt})) && propAllTokens(shipments)
}

// TestBookReferencesProp: an INBOUND booking needs at least one distinct, non-blank ASN and
// no cpt id or shipments; an OUTBOUND one needs a cpt id or a shipment and no ASN.
func TestBookReferencesProp(t *testing.T) {
	tokens := []string{"A1", "A2", "", "  ", "bad\x00ref"}
	rapid.Check(t, func(t *rapid.T) {
		direction := rapid.SampledFrom([]string{"INBOUND", "OUTBOUND"}).Draw(t, "direction")
		asns := rapid.SliceOfN(rapid.SampledFrom(tokens), 0, 3).Draw(t, "asns")
		shipments := rapid.SliceOfN(rapid.SampledFrom(tokens), 0, 2).Draw(t, "shipments")
		cpt := rapid.SampledFrom(tokens).Draw(t, "cpt")
		_, _, err := da.Book(da.BookParams{
			ID: "appt-123e4567-e89b-12d3-a456-426614174000", SiteID: "WH1", DoorCode: "D-01", Direction: direction, Carrier: "ACME",
			WindowStart: propBase, WindowEnd: propBase.Add(time.Hour), ASNNumbers: asns, CPTID: cpt, ShipmentRefs: shipments, Now: propBase,
		})
		if want := wantBookRefsOK(direction, asns, cpt, shipments); want != (err == nil) {
			t.Fatalf("Book(%s asns=%q cpt=%q shipments=%q) err=%v, want ok=%v", direction, asns, cpt, shipments, err, want)
		}
	})
}
