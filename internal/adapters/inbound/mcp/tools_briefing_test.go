package mcp_test

import (
	"context"
	"strings"
	"testing"
	"time"

	"github.com/claudioed/dock-scheduling/internal/application/usecases"
)

type briefingResult struct {
	SiteID    string `json:"siteId"`
	From      string `json:"from"`
	To        string `json:"to"`
	Truncated bool   `json:"truncated"`
	Counts    struct {
		Appointments, OverbookedHours, MissingReferences, AtRisk, SuspendedCarriers int
	} `json:"counts"`
	OverbookedHours   []struct{ Appointments, OpenDoors int } `json:"overbookedHours"`
	MissingReferences []struct {
		AppointmentID, DoorCode, Reason string
		Detail                          []string
	} `json:"missingReferences"`
	AtRisk []struct {
		AppointmentID string
		AtRiskCause   *string
		EtaAt         *string
	} `json:"atRisk"`
	SuspendedCarriers []struct {
		SCAC         string
		Appointments []struct{ AppointmentID string }
	} `json:"suspendedCarriers"`
}

func briefingArgs() map[string]any { return map[string]any{"siteId": "WH1", "date": "2030-01-07"} }

func TestGetDockBriefingOfAQuietDayHasNothingToReport(t *testing.T) {
	h := newHarness(t)
	seedClosedDoor(h) // INBOUND D-IN 08:00-10:00, ASN-1
	var b briefingResult
	h.ok("get_dock_briefing", briefingArgs(), &b)
	if b.SiteID != "WH1" || b.From != "2030-01-07T00:00:00Z" || b.To != "2030-01-08T00:00:00Z" || b.Counts.Appointments != 1 {
		t.Fatalf("briefing = %+v", b)
	}
	if len(b.OverbookedHours)+len(b.MissingReferences)+len(b.AtRisk)+len(b.SuspendedCarriers) != 0 {
		t.Fatalf("nothing to report yet: %+v", b)
	}
}

func TestGetDockBriefingListsTheAtRiskAndTheMissingReferencesAndChangesNothing(t *testing.T) {
	h := newHarness(t)
	ctx := context.Background()
	id := seedClosedDoor(h)
	if _, err := h.svc.ReportEta(ctx, usecases.EtaCommand{AppointmentID: id, EtaAt: at10.Add(time.Hour)}); err != nil {
		t.Fatal(err)
	}
	if err := h.store.Asns().Cancel(ctx, "ASN-1"); err != nil {
		t.Fatal(err)
	}
	var b briefingResult
	h.ok("get_dock_briefing", briefingArgs(), &b)
	if b.Counts.AtRisk != 1 || b.Counts.MissingReferences != 1 || len(b.AtRisk) != 1 || len(b.MissingReferences) != 1 {
		t.Fatalf("briefing = %+v", b)
	}
	if r := b.AtRisk[0]; r.AppointmentID != id || r.AtRiskCause == nil || r.EtaAt == nil {
		t.Fatalf("at risk = %+v", r)
	}
	if m := b.MissingReferences[0]; m.AppointmentID != id || m.Reason != "UNKNOWN_OR_CANCELLED_ASN" || strings.Join(m.Detail, ",") != "ASN-1" {
		t.Fatalf("missing = %+v", m)
	}
	if len(h.svc.initiators) != 1 { // only the ETA report above: the briefing is a read
		t.Fatalf("a read must not run a write: %v", h.svc.initiators)
	}
}

func TestGetDockBriefingListsSuspendedCarriersThatStillHoldBookings(t *testing.T) {
	h := newHarness(t)
	ctx := context.Background()
	id := h.seedBooking(usecases.BookCommand{DoorCode: "D-IN", Direction: "INBOUND", Carrier: "ACME Freight", CarrierSCAC: "ACMF", WindowStart: at8, WindowEnd: at10, ASNNumbers: []string{"ASN-1"}})
	if _, err := h.svc.RegisterCarrier(ctx, usecases.RegisterCarrierCommand{SCAC: "ACMF", Name: "ACME Freight"}); err != nil {
		t.Fatal(err)
	}
	if _, err := h.svc.SuspendCarrier(ctx, usecases.SuspendCarrierCommand{SCAC: "ACMF", Reason: "insurance lapsed"}); err != nil {
		t.Fatal(err)
	}
	var b briefingResult
	h.ok("get_dock_briefing", briefingArgs(), &b)
	if b.Counts.SuspendedCarriers != 1 || len(b.SuspendedCarriers) != 1 || b.SuspendedCarriers[0].SCAC != "ACMF" || len(b.SuspendedCarriers[0].Appointments) != 1 || b.SuspendedCarriers[0].Appointments[0].AppointmentID != id {
		t.Fatalf("suspended = %+v", b.SuspendedCarriers)
	}
}

func TestGetDockBriefingTakesTheDayInTheZoneAsked(t *testing.T) {
	h := newHarness(t)
	var b briefingResult
	// 2030-03-10 is the day the clocks go forward in the US: 23 hours.
	h.ok("get_dock_briefing", map[string]any{"siteId": "WH1", "date": "2030-03-10", "timezone": "America/Chicago"}, &b)
	from, err1 := time.Parse(time.RFC3339, b.From)
	to, err2 := time.Parse(time.RFC3339, b.To)
	if err1 != nil || err2 != nil || to.Sub(from) != 23*time.Hour || !strings.HasSuffix(b.From, "-06:00") || !strings.HasSuffix(b.To, "-05:00") {
		t.Fatalf("range = %s .. %s", b.From, b.To)
	}
	// 08:00-10:00 UTC on 7 January is 02:00-04:00 on 7 January in Chicago: that visit is in the day of 7 January in both
	// zones, and in neither zone's 6 January or 8 January.
	h2 := newHarness(t)
	seedClosedDoor(h2)
	for date, want := range map[string]int{"2030-01-06": 0, "2030-01-07": 1, "2030-01-08": 0} {
		var utc, chi briefingResult
		h2.ok("get_dock_briefing", map[string]any{"siteId": "WH1", "date": date}, &utc)
		h2.ok("get_dock_briefing", map[string]any{"siteId": "WH1", "date": date, "timezone": "America/Chicago"}, &chi)
		if utc.Counts.Appointments != want || chi.Counts.Appointments != want {
			t.Errorf("%s: UTC %d, Chicago %d, want %d", date, utc.Counts.Appointments, chi.Counts.Appointments, want)
		}
	}
	// 20:00 UTC on 7 January is 14:00 in Chicago on the 7th, but 05:00 on the 8th in Tokyo.
	h3 := newHarness(t)
	h3.seedBooking(usecases.BookCommand{DoorCode: "D-IN", Direction: "INBOUND", Carrier: "ACME Freight", WindowStart: at8.Add(12 * time.Hour), WindowEnd: at8.Add(14 * time.Hour), ASNNumbers: []string{"ASN-1"}})
	var tokyo7, tokyo8 briefingResult
	h3.ok("get_dock_briefing", map[string]any{"siteId": "WH1", "date": "2030-01-07", "timezone": "Asia/Tokyo"}, &tokyo7)
	h3.ok("get_dock_briefing", map[string]any{"siteId": "WH1", "date": "2030-01-08", "timezone": "Asia/Tokyo"}, &tokyo8)
	if tokyo7.Counts.Appointments != 0 || tokyo8.Counts.Appointments != 1 {
		t.Fatalf("Tokyo 7 January %d, 8 January %d", tokyo7.Counts.Appointments, tokyo8.Counts.Appointments)
	}
}

func TestGetDockBriefingRefusesWhatItCannotAnswer(t *testing.T) {
	h := newHarness(t)
	for name, c := range map[string]struct {
		args map[string]any
		want string
	}{
		"no site":      {map[string]any{"siteId": "", "date": "2030-01-07"}, "invalid-argument:"},
		"no date":      {map[string]any{"siteId": "WH1"}, "validating"},
		"bad date":     {map[string]any{"siteId": "WH1", "date": "7 January"}, "invalid-argument:"},
		"bad timezone": {map[string]any{"siteId": "WH1", "date": "2030-01-07", "timezone": "Mars/Olympus"}, "invalid-argument:"},
	} {
		if msg := h.fail("get_dock_briefing", c.args); !strings.HasPrefix(msg, c.want) {
			t.Errorf("%s: %s", name, msg)
		}
	}
}
