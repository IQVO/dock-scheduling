package usecases_test

import (
	"context"
	"errors"
	"fmt"
	"strings"
	"testing"
	"time"

	"github.com/claudioed/dock-scheduling/internal/application/repository"
	"github.com/claudioed/dock-scheduling/internal/application/usecases"
	"github.com/claudioed/dock-scheduling/internal/application/views"
)

var (
	dayStart = time.Date(2030, 1, 7, 0, 0, 0, 0, time.UTC)
	dayEnd   = dayStart.Add(24 * time.Hour)
)

func (e *env) brief() views.BriefingView {
	e.t.Helper()
	v, err := e.svc.GetDockBriefing(context.Background(), usecases.BriefingQuery{SiteID: "WH1", From: dayStart, To: dayEnd})
	if err != nil {
		e.t.Fatal(err)
	}
	return v
}

// closeDoor schedules a closure straight on the calendar aggregate, the way a
// physical door change that bypassed the booking guard would have left it.
func (e *env) closeDoor(door string, from, to time.Time) {
	e.t.Helper()
	cal, err := e.store.Calendars().Get(context.Background(), "WH1")
	must(e.t, err)
	loaded := cal.Version()
	_, _, err = cal.ScheduleClosure(cloN(9), door, from, to, "repair", nil, t0)
	must(e.t, err)
	must(e.t, e.store.Calendars().Save(context.Background(), cal, loaded))
}

func TestAQuietDayBriefsNothingAndEveryListIsPresent(t *testing.T) {
	e := newEnv(t)
	v := e.brief()
	if v.SiteID != "WH1" || !v.GeneratedAt.Equal(t0) || !v.From.Equal(dayStart) || !v.To.Equal(dayEnd) || v.Truncated {
		t.Fatalf("briefing = %+v", v)
	}
	if v.Counts != (views.BriefingCountsView{}) {
		t.Fatalf("counts = %+v", v.Counts)
	}
	if v.OverbookedHours == nil || v.MissingReferences == nil || v.AtRisk == nil || v.SuspendedCarriers == nil {
		t.Fatalf("an empty list is an empty list, not a missing one: %+v", v)
	}
}

func TestAnHourWithMoreTrucksThanOpenDoorsIsOverbooked(t *testing.T) {
	e := newEnv(t)
	e.book(inboundCmd("D-IN", at8, at9))
	e.book(inboundCmd("D-BOTH", at8, at9, "ASN-2"))
	e.book(inboundCmd("D-BOTH2", at8, at9, "ASN-3"))
	e.book(outboundCmd("D-OUT", at8, at9))
	if v := e.brief(); len(v.OverbookedHours) != 0 || v.Counts.Appointments != 4 {
		t.Fatalf("four trucks on four doors fit: %+v", v)
	}
	e.closeDoor("D-IN", at8, at10)
	v := e.brief()
	if len(v.OverbookedHours) != 1 {
		t.Fatalf("overbooked = %+v", v.OverbookedHours)
	}
	h := v.OverbookedHours[0]
	if got := fmt.Sprintf("%s-%s %d>%d", hhmm(h.From), hhmm(h.To), h.Appointments, h.OpenDoors); got != "08:00-09:00 4>3" || v.Counts.OverbookedHours != 1 {
		t.Fatalf("hour = %s, counts %+v", got, v.Counts)
	}
}

func TestTheDayIsTheRangeAskedForAndOnlyActiveAppointmentsCount(t *testing.T) {
	e := newEnv(t)
	e.book(inboundCmd("D-IN", at8, at9))
	next := e.book(inboundCmd("D-BOTH", at8.Add(24*time.Hour), at9.Add(24*time.Hour), "ASN-2"))
	gone := e.book(inboundCmd("D-BOTH2", at10, at11, "ASN-3"))
	_, err := e.svc.CancelAppointment(context.Background(), usecases.CancelCommand{AppointmentID: gone, Reason: "SITE_REQUEST"})
	must(t, err)
	if v := e.brief(); v.Counts.Appointments != 1 {
		t.Fatalf("the next day's and the cancelled ones are not today's: %+v (%s)", v.Counts, next)
	}
	// Another site's appointments are not this site's.
	other, err := e.svc.GetDockBriefing(context.Background(), usecases.BriefingQuery{SiteID: "WH2", From: dayStart, To: dayEnd})
	if err != nil || other.Counts.Appointments != 0 {
		t.Fatalf("WH2 = %+v, %v", other.Counts, err)
	}
}

func TestAppointmentsWhoseReferencesNoLongerPassTheBookingRuleAreListedWithTheReason(t *testing.T) {
	e := newEnv(t)
	ctx := context.Background()
	in := e.book(inboundCmd("D-IN", at8, at9))
	ok := e.book(inboundCmd("D-BOTH", at8, at9, "ASN-2"))
	out := e.book(outboundCmd("D-OUT", at8, at9))
	if v := e.brief(); len(v.MissingReferences) != 0 {
		t.Fatalf("everything is registered: %+v", v.MissingReferences)
	}
	must(t, e.store.Asns().Cancel(ctx, "ASN-1"))
	must(t, e.store.Cutoffs().Replace(ctx, "WH1", "UTC", []repository.Cutoff{}))
	v := e.brief()
	if v.Counts.MissingReferences != 2 || len(v.MissingReferences) != 2 {
		t.Fatalf("missing = %+v", v.MissingReferences)
	}
	got := map[string]string{}
	for _, m := range v.MissingReferences {
		got[m.AppointmentID] = m.Reason + " " + strings.Join(m.Detail, ",") + " " + m.DoorCode + " " + m.Direction
	}
	if got[in] != "UNKNOWN_OR_CANCELLED_ASN ASN-1 D-IN INBOUND" || got[out] != "MISSING_OUTBOUND_REFERENCE WH1-1500 D-OUT OUTBOUND" || got[ok] != "" {
		t.Fatalf("missing = %v", got)
	}
}

func TestAnInboundVisitNamesOnlyTheASNsThatFailTheRule(t *testing.T) {
	e := newEnv(t)
	id := e.book(inboundCmd("D-IN", at8, at9, "ASN-1", "ASN-2"))
	must(t, e.store.Asns().Cancel(context.Background(), "ASN-2"))
	v := e.brief()
	if len(v.MissingReferences) != 1 || v.MissingReferences[0].AppointmentID != id || strings.Join(v.MissingReferences[0].Detail, ",") != "ASN-2" {
		t.Fatalf("missing = %+v", v.MissingReferences)
	}
}

func TestAnOutboundVisitWithAShipmentReferenceNeedsNoCutoff(t *testing.T) {
	e := newEnv(t)
	cmd := outboundCmd("D-OUT", at8, at9)
	cmd.CPTID, cmd.ShipmentRefs = "", []string{"SHP-1"}
	e.book(cmd)
	if v := e.brief(); len(v.MissingReferences) != 0 {
		t.Fatalf("missing = %+v", v.MissingReferences)
	}
}

func TestOnlyBookedAppointmentsAreHeldToTheirReferences(t *testing.T) {
	e := newEnv(t)
	id := e.book(inboundCmd("D-IN", at8, at9))
	_, err := e.svc.CancelAppointment(context.Background(), usecases.CancelCommand{AppointmentID: id, Reason: "SITE_REQUEST"})
	must(t, err)
	must(t, e.store.Asns().Cancel(context.Background(), "ASN-1"))
	if v := e.brief(); len(v.MissingReferences) != 0 {
		t.Fatalf("a cancelled visit needs no references: %+v", v.MissingReferences)
	}
}

func TestAtRiskArrivalsComeFromTheAtRiskListing(t *testing.T) {
	e := newEnv(t)
	late := e.book(inboundCmd("D-IN", at8, at9))
	e.book(inboundCmd("D-BOTH", at10, at11, "ASN-2"))
	_, err := e.svc.ReportEta(context.Background(), usecases.EtaCommand{AppointmentID: late, EtaAt: at9.Add(time.Hour)})
	must(t, err)
	v := e.brief()
	if v.Counts.AtRisk != 1 || len(v.AtRisk) != 1 {
		t.Fatalf("at risk = %+v", v.AtRisk)
	}
	r := v.AtRisk[0]
	if got := fmt.Sprintf("%v %s %s %s", r.AppointmentID == late, r.DoorCode, hhmm(r.WindowStart), r.CarrierSCAC); got != "true D-IN 08:00 ACMF" || r.AtRiskCause == "" || r.EtaAt == nil || !r.EtaAt.Equal(at9.Add(time.Hour)) {
		t.Fatalf("row = %+v", r)
	}
	// The same appointments the at-risk listing answers for the site.
	listed, err := e.svc.ListAtRisk(context.Background(), "WH1", 100, "")
	if err != nil || len(listed.Items) != 1 || listed.Items[0].AppointmentID != late {
		t.Fatalf("listing = %+v, %v", listed, err)
	}
}

func TestSuspendedCarriersThatStillHoldBookingsAreListedWithThem(t *testing.T) {
	e := newEnv(t)
	e.registerCarrier("ACMF", "ACME Freight", "", "")
	e.registerCarrier("GOOD", "Good Freight", "", "")
	held := e.book(inboundCmd("D-IN", at8, at9))
	cmd := inboundCmd("D-BOTH", at8, at9, "ASN-2")
	cmd.CarrierSCAC = "GOOD"
	e.book(cmd)
	if v := e.brief(); len(v.SuspendedCarriers) != 0 {
		t.Fatalf("nobody is suspended: %+v", v.SuspendedCarriers)
	}
	e.suspend("ACMF")
	e.registerCarrier("IDLE", "Idle Freight", "", "")
	e.suspend("IDLE") // suspended, but holds nothing today
	v := e.brief()
	if v.Counts.SuspendedCarriers != 1 || len(v.SuspendedCarriers) != 1 {
		t.Fatalf("suspended = %+v", v.SuspendedCarriers)
	}
	c := v.SuspendedCarriers[0]
	if c.SCAC != "ACMF" || c.Name != "ACME Freight" || c.SuspensionReason != "insurance lapsed" || c.SuspendedAt == nil || len(c.Appointments) != 1 || c.Appointments[0].AppointmentID != held {
		t.Fatalf("carrier = %+v", c)
	}
}

func TestEveryListIsCutAtTheCapButTheCountsStayExact(t *testing.T) {
	e := newEnv(t)
	ctx := context.Background()
	// One-hour outbound visits from 06:00 to 24:00 on the three doors that take them: 54 of them, more than the cap.
	n := 0
	for _, d := range []string{"D-OUT", "D-BOTH", "D-BOTH2"} {
		for h := 6; h < 24; h++ {
			start := dayStart.Add(time.Duration(h) * time.Hour)
			e.book(outboundCmd(d, start, start.Add(time.Hour)))
			n++
		}
	}
	must(t, e.store.Cutoffs().Replace(ctx, "WH1", "UTC", []repository.Cutoff{}))
	v := e.brief()
	if v.Counts.MissingReferences != n || len(v.MissingReferences) != usecases.BriefingListCap || !v.Truncated {
		t.Fatalf("missing: count %d (want %d), listed %d, truncated %v", v.Counts.MissingReferences, n, len(v.MissingReferences), v.Truncated)
	}
}

func TestABriefingRefusesWhatItCannotAnswer(t *testing.T) {
	e := newEnv(t)
	ctx := context.Background()
	for name, q := range map[string]usecases.BriefingQuery{
		"empty range":     {SiteID: "WH1", From: dayStart, To: dayStart},
		"backwards":       {SiteID: "WH1", From: dayEnd, To: dayStart},
		"longer than 25h": {SiteID: "WH1", From: dayStart, To: dayStart.Add(25*time.Hour + time.Minute)},
	} {
		if _, err := e.svc.GetDockBriefing(ctx, q); !errors.Is(err, usecases.ErrInvalidBriefingQuery) {
			t.Errorf("%s: %v", name, err)
		}
	}
	if _, err := e.svc.GetDockBriefing(ctx, usecases.BriefingQuery{SiteID: " ", From: dayStart, To: dayEnd}); err == nil {
		t.Error("a blank site must be refused")
	}
	if _, err := e.svc.GetDockBriefing(ctx, usecases.BriefingQuery{SiteID: "WH1", From: dayStart, To: dayStart.Add(25 * time.Hour)}); err != nil {
		t.Errorf("a 25 hour day (the clocks go back) is answered: %v", err)
	}
}
