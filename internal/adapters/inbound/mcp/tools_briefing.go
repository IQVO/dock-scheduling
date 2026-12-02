package mcp

import (
	"context"
	"time"

	"github.com/modelcontextprotocol/go-sdk/mcp"

	"github.com/claudioed/dock-scheduling/internal/application/usecases"
	"github.com/claudioed/dock-scheduling/internal/application/views"
)

// get_dock_briefing (ADR 0016, YF-34): the pre-shift read of one site and day.
// L1: it reads the repositories and the local copies and changes nothing.

func (d Deps) registerBriefingTools(server *mcp.Server) {
	addTool(server, &mcp.Tool{
		Name: "get_dock_briefing",
		Description: "The pre-shift briefing of a site for one day, in one read. Give siteId and date (YYYY-MM-DD); timezone (an IANA name such as America/Chicago, default UTC) says whose day it is. Returns: " +
			"overbookedHours (hours with more active appointments than doors that can take a truck: a door closed or outside its operating hours for any part of an hour counts as closed for it); " +
			"missingReferences (BOOKED appointments whose ASNs are unknown or cancelled, or an outbound visit with neither a shipment reference nor a known cpt id, checked with the booking rule against the local copies as they are now, with the reason); " +
			"atRisk (BOOKED appointments flagged at risk, the same listing as list_at_risk_appointments, with the cause and the ETA); " +
			"suspendedCarriers (suspended carriers that still hold BOOKED appointments that day, with those appointments). " +
			"counts are exact; each list is cut at 50 rows (truncated=true says so: page list_appointments for the rest). It changes nothing.",
		Annotations: &mcp.ToolAnnotations{ReadOnlyHint: true},
		Meta:        authorityMeta(authorityL1),
	}, d.getDockBriefing)
}

type briefingInput struct {
	SiteID   string `json:"siteId" jsonschema:"the site to brief"`
	Date     string `json:"date" jsonschema:"the day, YYYY-MM-DD, in the given time zone"`
	Timezone string `json:"timezone,omitempty" jsonschema:"optional IANA time zone name whose day it is, default UTC"`
}

type briefingCountsOut struct {
	Appointments      int `json:"appointments"`
	OverbookedHours   int `json:"overbookedHours"`
	MissingReferences int `json:"missingReferences"`
	AtRisk            int `json:"atRisk"`
	SuspendedCarriers int `json:"suspendedCarriers"`
}

type overbookedHourOut struct {
	From         time.Time `json:"from"`
	To           time.Time `json:"to"`
	Appointments int       `json:"appointments"`
	OpenDoors    int       `json:"openDoors"`
}

type missingReferenceOut struct {
	AppointmentID string    `json:"appointmentId"`
	DoorCode      string    `json:"doorCode"`
	Direction     string    `json:"direction"`
	CarrierSCAC   *string   `json:"carrierScac"`
	WindowStart   time.Time `json:"windowStart"`
	WindowEnd     time.Time `json:"windowEnd"`
	Reason        string    `json:"reason"`
	Detail        []string  `json:"detail"`
}

type briefingAppointmentOut struct {
	AppointmentID string     `json:"appointmentId"`
	DoorCode      string     `json:"doorCode"`
	Direction     string     `json:"direction"`
	CarrierSCAC   *string    `json:"carrierScac"`
	WindowStart   time.Time  `json:"windowStart"`
	WindowEnd     time.Time  `json:"windowEnd"`
	AtRiskCause   *string    `json:"atRiskCause"`
	EtaAt         *time.Time `json:"etaAt"`
}

type suspendedCarrierOut struct {
	SCAC             string                   `json:"scac"`
	Name             string                   `json:"name"`
	SuspensionReason *string                  `json:"suspensionReason"`
	SuspendedAt      *time.Time               `json:"suspendedAt"`
	Appointments     []briefingAppointmentOut `json:"appointments"`
}

type briefingOut struct {
	SiteID            string                   `json:"siteId"`
	From              time.Time                `json:"from"`
	To                time.Time                `json:"to"`
	GeneratedAt       time.Time                `json:"generatedAt"`
	Counts            briefingCountsOut        `json:"counts"`
	Truncated         bool                     `json:"truncated"`
	OverbookedHours   []overbookedHourOut      `json:"overbookedHours"`
	MissingReferences []missingReferenceOut    `json:"missingReferences"`
	AtRisk            []briefingAppointmentOut `json:"atRisk"`
	SuspendedCarriers []suspendedCarrierOut    `json:"suspendedCarriers"`
}

// dayRange turns a date and a zone into the half-open range of that local day
// (23 or 25 hours when the clocks change).
func dayRange(date, zone string) (time.Time, time.Time, error) {
	loc := time.UTC
	if zone != "" {
		l, err := time.LoadLocation(zone)
		if err != nil {
			return time.Time{}, time.Time{}, argError("timezone must be an IANA time zone name such as America/Chicago, got %q", zone)
		}
		loc = l
	}
	day, err := time.ParseInLocation(time.DateOnly, date, loc)
	if err != nil {
		return time.Time{}, time.Time{}, argError("date must be YYYY-MM-DD, got %q", date)
	}
	return day, day.AddDate(0, 0, 1), nil
}

func (d Deps) getDockBriefing(ctx context.Context, in briefingInput) (briefingOut, error) {
	if err := requireText("siteId", in.SiteID); err != nil {
		return briefingOut{}, err
	}
	if err := requireText("date", in.Date); err != nil {
		return briefingOut{}, err
	}
	from, to, err := dayRange(in.Date, in.Timezone)
	if err != nil {
		return briefingOut{}, err
	}
	v, err := d.Service.GetDockBriefing(ctx, usecases.BriefingQuery{SiteID: in.SiteID, From: from, To: to})
	if err != nil {
		return briefingOut{}, err
	}
	return toBriefing(v), nil
}

func toBriefing(v views.BriefingView) briefingOut {
	out := briefingOut{
		SiteID: v.SiteID, From: v.From, To: v.To, GeneratedAt: v.GeneratedAt.UTC(), Truncated: v.Truncated,
		Counts:            briefingCountsOut(v.Counts),
		OverbookedHours:   make([]overbookedHourOut, 0, len(v.OverbookedHours)),
		MissingReferences: make([]missingReferenceOut, 0, len(v.MissingReferences)),
		AtRisk:            briefingAppointments(v.AtRisk),
		SuspendedCarriers: make([]suspendedCarrierOut, 0, len(v.SuspendedCarriers)),
	}
	for _, h := range v.OverbookedHours {
		out.OverbookedHours = append(out.OverbookedHours, overbookedHourOut(h))
	}
	for _, m := range v.MissingReferences {
		out.MissingReferences = append(out.MissingReferences, missingReferenceOut{
			AppointmentID: m.AppointmentID, DoorCode: m.DoorCode, Direction: m.Direction, CarrierSCAC: orNil(m.CarrierSCAC),
			WindowStart: m.WindowStart, WindowEnd: m.WindowEnd, Reason: m.Reason, Detail: m.Detail,
		})
	}
	for _, c := range v.SuspendedCarriers {
		out.SuspendedCarriers = append(out.SuspendedCarriers, suspendedCarrierOut{
			SCAC: c.SCAC, Name: c.Name, SuspensionReason: orNil(c.SuspensionReason), SuspendedAt: c.SuspendedAt, Appointments: briefingAppointments(c.Appointments),
		})
	}
	return out
}

func briefingAppointments(rows []views.BriefingAppointmentView) []briefingAppointmentOut {
	out := make([]briefingAppointmentOut, 0, len(rows))
	for _, a := range rows {
		out = append(out, briefingAppointmentOut{
			AppointmentID: a.AppointmentID, DoorCode: a.DoorCode, Direction: a.Direction, CarrierSCAC: orNil(a.CarrierSCAC),
			WindowStart: a.WindowStart, WindowEnd: a.WindowEnd, AtRiskCause: orNil(a.AtRiskCause), EtaAt: a.EtaAt,
		})
	}
	return out
}
