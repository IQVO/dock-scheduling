package a2a_test

import (
	"context"
	"strings"
	"testing"
	"time"

	"github.com/claudioed/dock-scheduling/internal/application/usecases"
)

func inboundBooking(door, asn string, from, to time.Time) usecases.BookCommand {
	return usecases.BookCommand{
		DoorCode: door, Direction: "INBOUND", Carrier: "ACME Freight", WindowStart: from, WindowEnd: to, ASNNumbers: []string{asn},
	}
}

func TestOptionsAnswersRulesAndFreeWindows(t *testing.T) {
	h := newHarness(t)
	h.seedBooking(inboundBooking("D-IN", "ASN-2", at9, at10)) // 09:00-10:00 on D-IN
	before := len(h.eventNames())

	env, text := h.wire.skill(t, skillOptions, optionsArgs(map[string]any{"doorCodes": []string{"D-IN"}}))
	o := env.Data.Options
	if env.Problem != nil || o == nil || env.Skill != skillOptions {
		t.Fatalf("envelope = %+v", env)
	}
	assertDefaultRules(t, o)
	assertFreeAroundTheBooking(t, o)
	if !strings.Contains(o.NextStep, skillWrite) || !strings.Contains(o.NextStep, "operation=book") {
		t.Errorf("next step = %q", o.NextStep)
	}
	if !strings.HasPrefix(text, "WH1 INBOUND 2030-01-07T08:00:00Z..2030-01-07T12:00:00Z: 1 door(s), 2 free window(s)") {
		t.Errorf("summary = %q", text)
	}
	if len(h.eventNames()) != before || len(h.svc.initiators) != 0 {
		t.Error("a read skill must persist nothing")
	}
}

func assertDefaultRules(t *testing.T, o *wireOptions) {
	t.Helper()
	r := o.Requirements
	if r.SlotGranularityMinutes != 15 || r.MaxWindowMinutes != 240 || r.ArrivalToleranceMinutes != 15 || r.NoShowGraceMinutes != 60 {
		t.Errorf("requirements = %+v, want the default calendar rules", r)
	}
	if !strings.HasPrefix(r.RequiredReferences, "asnNumbers") || !strings.Contains(r.WindowRule, "15-minute") {
		t.Errorf("references/window rule = %q / %q", r.RequiredReferences, r.WindowRule)
	}
}

func assertFreeAroundTheBooking(t *testing.T, o *wireOptions) {
	t.Helper()
	if o.DoorsSource != "requested" || len(o.Doors) != 1 || o.Doors[0].DoorCode != "D-IN" || !o.Doors[0].Found || o.Doors[0].SiteID != "WH1" {
		t.Fatalf("doors = %+v (%s)", o.Doors, o.DoorsSource)
	}
	free := o.Doors[0].FreeWindows
	if len(free) != 2 || !free[0].Start.Equal(at8) || !free[0].End.Equal(at9) || !free[1].Start.Equal(at10) || !free[1].End.Equal(at12) {
		t.Fatalf("free windows = %+v, want 08-09 and 10-12 around the booking", free)
	}
}

func TestOptionsMinutesNarrowsTheFreeWindows(t *testing.T) {
	h := newHarness(t)
	h.seedBooking(inboundBooking("D-IN", "ASN-2", at9, at10))
	env, _ := h.wire.skill(t, skillOptions, optionsArgs(map[string]any{"doorCodes": []string{"D-IN"}, "minutes": 120}))
	free := env.Data.Options.Doors[0].FreeWindows
	if len(free) != 1 || !free[0].Start.Equal(at10) {
		t.Fatalf("free windows = %+v, want only the 2-hour 10-12 window", free)
	}
}

func TestOptionsDiscoversDoorsFromTheSitesAppointmentsAndHours(t *testing.T) {
	h := newHarness(t)
	h.seedBooking(inboundBooking("D-IN", "ASN-2", at9, at10))
	if _, err := h.svc.DeclareOperatingHours(context.Background(), "WH1", []usecases.HoursInput{
		{DoorCode: "D-BOTH", Weekday: "MON", OpensAt: "06:00", ClosesAt: "22:00", Timezone: "UTC"},
	}); err != nil {
		t.Fatal(err)
	}
	env, _ := h.wire.skill(t, skillOptions, optionsArgs(nil))
	o := env.Data.Options
	if o.DoorsSource != "discovered" || len(o.Doors) != 2 || o.Doors[0].DoorCode != "D-BOTH" || o.Doors[1].DoorCode != "D-IN" {
		t.Fatalf("doors = %+v (%s), want D-BOTH (hours) and D-IN (appointment), sorted", o.Doors, o.DoorsSource)
	}
	if !contains(o.Notes, "name it in doorCodes") {
		t.Errorf("notes = %v, want the discovery limit stated", o.Notes)
	}
	// An OUTBOUND ask does not discover the inbound booking's door.
	env, _ = h.wire.skill(t, skillOptions, optionsArgs(map[string]any{"direction": "OUTBOUND"}))
	for _, d := range env.Data.Options.Doors {
		if d.DoorCode == "D-IN" {
			t.Errorf("an inbound appointment's door was discovered for OUTBOUND: %+v", env.Data.Options.Doors)
		}
	}
	if !strings.HasPrefix(env.Data.Options.Requirements.RequiredReferences, "cptId") {
		t.Errorf("OUTBOUND references = %q", env.Data.Options.Requirements.RequiredReferences)
	}
}

func TestOptionsAnswersNoDoorsHonestly(t *testing.T) {
	h := newHarness(t)
	env, _ := h.wire.skill(t, skillOptions, optionsArgs(nil))
	o := env.Data.Options
	if env.Problem != nil || len(o.Doors) != 0 || !contains(o.Notes, "no door was found") {
		t.Fatalf("options = %+v / %+v", o, env.Problem)
	}
}

func TestOptionsReportsDoorsThisContextDoesNotKnowOrOtherSites(t *testing.T) {
	h := newHarness(t)
	env, _ := h.wire.skill(t, skillOptions, optionsArgs(map[string]any{"doorCodes": []string{"NOPE", "D-W2", "D-IN", "D-IN"}}))
	doors := env.Data.Options.Doors
	if len(doors) != 3 {
		t.Fatalf("doors = %+v, want 3 (a repeated code is read once)", doors)
	}
	if doors[0].Found || doors[0].DoorCode != "NOPE" || doors[0].Detail == "" || len(doors[0].FreeWindows) != 0 {
		t.Errorf("unknown door = %+v", doors[0])
	}
	if !doors[1].Found || doors[1].SiteID != "WH2" || len(doors[1].FreeWindows) != 0 || !strings.Contains(doors[1].Detail, "WH2") {
		t.Errorf("another site's door = %+v", doors[1])
	}
	if !doors[2].Found || len(doors[2].FreeWindows) != 1 {
		t.Errorf("D-IN = %+v", doors[2])
	}
}

func TestOptionsShowsClosuresAndTheCarrierVerdict(t *testing.T) {
	h := newHarness(t)
	ctx := context.Background()
	if _, err := h.svc.ScheduleDoorClosure(ctx, usecases.ClosureCommand{SiteID: "WH1", DoorCode: "D-IN", From: at10, To: at11, Reason: "dock leveller repair"}); err != nil {
		t.Fatal(err)
	}
	if _, err := h.svc.RegisterCarrier(ctx, usecases.RegisterCarrierCommand{SCAC: "ACMF", Name: "ACME Freight"}); err != nil {
		t.Fatal(err)
	}
	if _, err := h.svc.SuspendCarrier(ctx, usecases.SuspendCarrierCommand{SCAC: "ACMF", Reason: "insurance lapsed"}); err != nil {
		t.Fatal(err)
	}
	env, _ := h.wire.skill(t, skillOptions, optionsArgs(map[string]any{"doorCodes": []string{"D-IN"}, "carrierScac": "ACMF"}))
	o := env.Data.Options
	assertClosureCarvedOut(t, o)
	c := o.Carrier
	if c == nil || !c.Registered || c.MayBook || c.Status != "SUSPENDED" || c.SuspensionReason != "insurance lapsed" {
		t.Fatalf("carrier = %+v, want a registered SUSPENDED carrier that may not book", c)
	}
	if !strings.HasPrefix(o.NextStep, "do not book") || !contains(o.Notes, "SUSPENDED") {
		t.Errorf("a suspended carrier must stop the plan: next step %q, notes %v", o.NextStep, o.Notes)
	}

	env, _ = h.wire.skill(t, skillOptions, optionsArgs(map[string]any{"doorCodes": []string{"D-IN"}, "carrierScac": "NEWC"}))
	if c := env.Data.Options.Carrier; c == nil || c.Registered || !c.MayBook {
		t.Fatalf("an unregistered SCAC is accepted (ADR 0012), got %+v", c)
	}
}

func assertClosureCarvedOut(t *testing.T, o *wireOptions) {
	t.Helper()
	if len(o.Requirements.Closures) != 1 || o.Requirements.Closures[0].DoorCode != "D-IN" {
		t.Errorf("closures = %+v", o.Requirements.Closures)
	}
	if free := o.Doors[0].FreeWindows; len(free) != 2 || !free[0].End.Equal(at10) || !free[1].Start.Equal(at11) {
		t.Errorf("free windows = %+v, want the closure carved out", free)
	}
}

func TestOptionsRefusesWhatTheUseCasesRefuse(t *testing.T) {
	h := newHarness(t)
	for name, tc := range map[string]struct {
		extra  map[string]any
		status int
		slug   string
	}{
		"unknown direction":    {map[string]any{"direction": "SIDEWAYS"}, 422, "invalid-direction"},
		"lower-case direction": {map[string]any{"direction": "inbound"}, 422, "invalid-direction"},
		"reversed window":      {map[string]any{"windowStart": rfc(at12), "windowEnd": rfc(at8)}, 400, "invalid-availability-query"},
		"window over 14 days":  {map[string]any{"windowEnd": rfc(at8.AddDate(0, 0, 15))}, 400, "invalid-availability-query"},
		"bad site":             {map[string]any{"siteId": "a b"}, 422, "invalid-site-id"},
		"bad door code":        {map[string]any{"doorCodes": []string{"a/b"}}, 422, "invalid-door-code"},
		"bad scac":             {map[string]any{"carrierScac": "x"}, 422, "invalid-scac"},
		"missing site":         {map[string]any{"siteId": ""}, 400, "invalid-argument"},
		"unknown argument":     {map[string]any{"minuts": 30}, 400, "invalid-argument"},
	} {
		t.Run(name, func(t *testing.T) {
			env, _ := h.wire.skill(t, skillOptions, optionsArgs(tc.extra))
			wantProblem(t, env, tc.status, tc.slug)
		})
	}
}
