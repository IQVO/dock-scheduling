package a2a

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"sort"
	"strings"
	"time"

	"github.com/claudioed/dock-scheduling/internal/application/repository"
	"github.com/claudioed/dock-scheduling/internal/application/usecases"
	"github.com/claudioed/dock-scheduling/internal/application/views"
	"github.com/claudioed/dock-scheduling/internal/domain/carrier"
	"github.com/claudioed/dock-scheduling/internal/domain/shared"
)

// Bounds of appointment_options.
const (
	// maxDoors caps the doors one answer reads availability for, named or
	// discovered: each door is one availability read.
	maxDoors = 10
	// maxFreeWindows caps the free windows listed per door; truncated says so.
	maxFreeWindows = 50
	// maxMinutes is GetDoorAvailability's own upper bound for `minutes`.
	maxMinutes = 240
	// discoveryPage is the one page of appointments read to discover doors.
	discoveryPage = usecases.MaxListLimit
)

// Where the doors of an answer came from.
const (
	doorsRequested  = "requested"
	doorsDiscovered = "discovered"
)

// optionsArgs is the argument shape of appointment_options. Names are
// camelCase, like the MCP surface; the snake_case names of other surfaces are
// deliberately not accepted.
type optionsArgs struct {
	SiteID      string   `json:"siteId"`
	Direction   string   `json:"direction"`
	WindowStart string   `json:"windowStart"`
	WindowEnd   string   `json:"windowEnd"`
	DoorCodes   []string `json:"doorCodes"`
	Minutes     int      `json:"minutes"`
	CarrierSCAC string   `json:"carrierScac"`
}

// optionsRequest is optionsArgs after validation.
type optionsRequest struct {
	siteID, direction, carrierSCAC string
	start, end                     time.Time
	doors                          []string
	minutes                        int
}

// parseOptionsArgs decodes and validates the arguments: strict names, the four
// required values, RFC 3339 bounds, the door list and the minutes range. The
// window ORDER and its 14-day limit are the use case's own refusal
// (invalid-availability-query), raised before any door is read.
func parseOptionsArgs(raw json.RawMessage) (optionsRequest, *problem) {
	var args optionsArgs
	if prob := decodeArguments(raw, &args, skillAppointmentOptions); prob != nil {
		return optionsRequest{}, prob
	}
	req, err := args.request()
	if err != nil {
		return optionsRequest{}, problemFromError(err)
	}
	return req, nil
}

func (a optionsArgs) request() (optionsRequest, error) {
	for _, field := range [][2]string{{"siteId", a.SiteID}, {"direction", a.Direction}} {
		if err := requireText(field[0], field[1]); err != nil {
			return optionsRequest{}, err
		}
	}
	start, err := parseTimestamp("windowStart", a.WindowStart)
	if err != nil {
		return optionsRequest{}, err
	}
	end, err := parseTimestamp("windowEnd", a.WindowEnd)
	if err != nil {
		return optionsRequest{}, err
	}
	if a.Minutes < 0 || a.Minutes > maxMinutes {
		return optionsRequest{}, argError("minutes must be 1..%d (omit it for the site's slot granularity)", maxMinutes)
	}
	if len(a.DoorCodes) > maxDoors {
		return optionsRequest{}, argError("doorCodes lists %d doors, at most %d", len(a.DoorCodes), maxDoors)
	}
	for _, code := range a.DoorCodes {
		if strings.TrimSpace(code) == "" {
			return optionsRequest{}, argError("doorCodes must not hold a blank door code")
		}
	}
	return optionsRequest{
		siteID: a.SiteID, direction: a.Direction, carrierSCAC: a.CarrierSCAC,
		start: start, end: end, doors: a.DoorCodes, minutes: a.Minutes,
	}, nil
}

// --- the answer -------------------------------------------------------------

type spanView struct {
	Start time.Time `json:"start"`
	End   time.Time `json:"end"`
}

type hoursView struct {
	DoorCode *string `json:"doorCode"`
	Weekday  string  `json:"weekday"`
	OpensAt  string  `json:"opensAt"`
	ClosesAt string  `json:"closesAt"`
	Timezone string  `json:"timezone"`
}

type closureView struct {
	ClosureID string    `json:"closureId"`
	DoorCode  string    `json:"doorCode"`
	From      time.Time `json:"from"`
	To        time.Time `json:"to"`
	Reason    string    `json:"reason"`
}

// bookingRequirements are the site's rules a booking is checked against, read
// from the dock calendar (the same view as get_dock_calendar).
type bookingRequirements struct {
	SlotGranularityMinutes  int           `json:"slotGranularityMinutes"`
	MaxWindowMinutes        int           `json:"maxWindowMinutes"`
	ArrivalToleranceMinutes int           `json:"arrivalToleranceMinutes"`
	NoShowGraceMinutes      int           `json:"noShowGraceMinutes"`
	WindowRule              string        `json:"windowRule"`
	RequiredReferences      string        `json:"requiredReferences"`
	OperatingHours          []hoursView   `json:"operatingHours"`
	Closures                []closureView `json:"closures"`
}

// carrierCheck answers whether the named carrier may book: a SUSPENDED carrier
// is refused (carrier-suspended); an unregistered SCAC is accepted (ADR 0012).
type carrierCheck struct {
	SCAC             string `json:"scac"`
	Registered       bool   `json:"registered"`
	Status           string `json:"status,omitempty"`
	MayBook          bool   `json:"mayBook"`
	SuspensionReason string `json:"suspensionReason,omitempty"`
}

// doorOptions is one door's free windows inside the asked window.
type doorOptions struct {
	DoorCode    string     `json:"doorCode"`
	Found       bool       `json:"found"`
	SiteID      string     `json:"siteId,omitempty"`
	FreeWindows []spanView `json:"freeWindows"`
	Truncated   bool       `json:"truncated"`
	Detail      string     `json:"detail,omitempty"`
}

// appointmentOptions is the DTO of the appointment_options skill.
type appointmentOptions struct {
	SiteID       string              `json:"siteId"`
	Direction    string              `json:"direction"`
	WindowStart  time.Time           `json:"windowStart"`
	WindowEnd    time.Time           `json:"windowEnd"`
	Requirements bookingRequirements `json:"requirements"`
	Carrier      *carrierCheck       `json:"carrier,omitempty"`
	DoorsSource  string              `json:"doorsSource"`
	Doors        []doorOptions       `json:"doors"`
	Notes        []string            `json:"notes"`
	NextStep     string              `json:"nextStep"`
}

func (o appointmentOptions) summary() string {
	free := 0
	for _, d := range o.Doors {
		free += len(d.FreeWindows)
	}
	return fmt.Sprintf("%s %s %s..%s: %d door(s), %d free window(s); slots on %d min, window at most %d min",
		o.SiteID, o.Direction, o.WindowStart.Format(time.RFC3339), o.WindowEnd.Format(time.RFC3339),
		len(o.Doors), free, o.Requirements.SlotGranularityMinutes, o.Requirements.MaxWindowMinutes)
}

// appointmentOptions is the composed read skill: one call returns what a
// booking needs. It runs the reads of the plan_dock_booking procedure of the
// MCP surface (the calendar rules, the carrier, the availability of each door
// and the appointments of the window, to find the doors) and persists nothing.
func (d Deps) appointmentOptions(ctx context.Context, raw json.RawMessage) (appointmentOptions, *problem) {
	req, prob := parseOptionsArgs(raw)
	if prob != nil {
		return appointmentOptions{}, prob
	}
	out, err := d.readOptions(ctx, req)
	if err != nil {
		return appointmentOptions{}, problemFromError(err)
	}
	return out, nil
}

func (d Deps) readOptions(ctx context.Context, req optionsRequest) (appointmentOptions, error) {
	if _, err := shared.ParseDirection(req.direction); err != nil {
		return appointmentOptions{}, err
	}
	if !req.end.After(req.start) || req.end.Sub(req.start) > usecases.MaxAvailabilityRange {
		return appointmentOptions{}, fmt.Errorf("%w: the window must run forward and cover at most 14 days", usecases.ErrInvalidAvailabilityQuery)
	}
	cal, err := d.Service.GetDockCalendar(ctx, req.siteID)
	if err != nil {
		return appointmentOptions{}, err
	}
	out := appointmentOptions{
		SiteID: req.siteID, Direction: req.direction, WindowStart: req.start, WindowEnd: req.end,
		Requirements: toRequirements(cal, req),
	}
	if req.carrierSCAC != "" {
		check, err := d.checkCarrier(ctx, req.carrierSCAC)
		if err != nil {
			return appointmentOptions{}, err
		}
		out.Carrier = &check
	}
	found, source, err := d.doorCodes(ctx, req, cal)
	if err != nil {
		return appointmentOptions{}, err
	}
	read := found[:min(len(found), maxDoors)]
	if out.Doors, err = d.readDoors(ctx, req, read); err != nil {
		return appointmentOptions{}, err
	}
	out.DoorsSource = source
	out.Notes = optionsNotes(out, len(found))
	out.NextStep = nextStep(out)
	return out, nil
}

func toRequirements(cal views.DockCalendarView, req optionsRequest) bookingRequirements {
	s := cal.Settings
	r := bookingRequirements{
		SlotGranularityMinutes: s.SlotGranularityMinutes, MaxWindowMinutes: s.MaxWindowMinutes,
		ArrivalToleranceMinutes: s.ArrivalToleranceMinutes, NoShowGraceMinutes: s.NoShowGraceMinutes,
		WindowRule: fmt.Sprintf("windowStart and windowEnd on the %d-minute slot grid, windowEnd after windowStart, at most %d minutes long, not in the past",
			s.SlotGranularityMinutes, s.MaxWindowMinutes),
		RequiredReferences: requiredReferences(req.direction),
		OperatingHours:     []hoursView{}, Closures: []closureView{},
	}
	for _, h := range cal.OperatingHours {
		r.OperatingHours = append(r.OperatingHours, hoursView{DoorCode: orNil(h.DoorCode), Weekday: h.Weekday, OpensAt: h.OpensAt, ClosesAt: h.ClosesAt, Timezone: h.Timezone})
	}
	for _, k := range cal.Closures {
		if !k.Lifted && k.From.Before(req.end) && k.To.After(req.start) {
			r.Closures = append(r.Closures, closureView{ClosureID: k.ClosureID, DoorCode: k.DoorCode, From: k.From.UTC(), To: k.To.UTC(), Reason: k.Reason})
		}
	}
	return r
}

func requiredReferences(direction string) string {
	if direction == string(shared.Inbound) {
		return "asnNumbers: at least one ASN number, each known and not cancelled and on no other active appointment (an ASN already booked is rescheduled, not booked again)"
	}
	return "cptId (a cutoff known for the site) or shipmentRefs (at least one); asnNumbers are optional"
}

// checkCarrier reads the registry: an unregistered SCAC may book (ADR 0012), a
// SUSPENDED one may not.
func (d Deps) checkCarrier(ctx context.Context, scac string) (carrierCheck, error) {
	v, err := d.Service.GetCarrier(ctx, scac)
	if errors.Is(err, carrier.ErrCarrierNotFound) {
		return carrierCheck{SCAC: scac, Registered: false, MayBook: true}, nil
	}
	if err != nil {
		return carrierCheck{}, err
	}
	return carrierCheck{
		SCAC: v.SCAC, Registered: true, Status: v.Status, MayBook: v.Status != string(carrier.Suspended), SuspensionReason: v.SuspensionReason,
	}, nil
}

// doorCodes is the doors to read: the ones the caller named, else the doors the
// site's per-door hours, per-door closures and its appointments in the window
// show, in order. There is no site-to-doors listing in the use cases (the doors
// are an event-fed copy keyed by code), so a door with none of these is found
// only by naming it.
func (d Deps) doorCodes(ctx context.Context, req optionsRequest, cal views.DockCalendarView) ([]string, string, error) {
	if len(req.doors) > 0 {
		return dedupe(req.doors), doorsRequested, nil
	}
	set := map[string]bool{}
	for _, h := range cal.OperatingHours {
		set[h.DoorCode] = h.DoorCode != ""
	}
	for _, k := range cal.Closures {
		set[k.DoorCode] = k.DoorCode != ""
	}
	page, err := d.Service.ListAppointments(ctx, repository.AppointmentFilter{SiteID: req.siteID, Direction: req.direction, From: req.start, To: req.end}, discoveryPage, "")
	if err != nil {
		return nil, "", err
	}
	for _, a := range page.Items {
		set[a.DoorCode] = true
	}
	codes := make([]string, 0, len(set))
	for code, keep := range set {
		if keep {
			codes = append(codes, code)
		}
	}
	sort.Strings(codes)
	return codes, doorsDiscovered, nil
}

func dedupe(in []string) []string {
	seen := map[string]bool{}
	out := make([]string, 0, len(in))
	for _, s := range in {
		if s = strings.TrimSpace(s); s != "" && !seen[s] {
			seen[s] = true
			out = append(out, s)
		}
	}
	return out
}

// readDoors reads the free windows of each door through GetDoorAvailability. A
// door this context does not know is an answer for that door (found=false),
// not a failure of the call; any other refusal fails the call.
func (d Deps) readDoors(ctx context.Context, req optionsRequest, codes []string) ([]doorOptions, error) {
	out := make([]doorOptions, 0, len(codes))
	for _, code := range codes {
		v, err := d.Service.GetDoorAvailability(ctx, code, req.start, req.end, req.minutes)
		switch {
		case errors.Is(err, usecases.ErrDoorNotFound):
			out = append(out, doorOptions{DoorCode: code, FreeWindows: []spanView{}, Detail: "no bookable dock door has this code (it may not be known here yet)"})
		case err != nil:
			return nil, err
		case v.SiteID != req.siteID:
			out = append(out, doorOptions{DoorCode: code, Found: true, SiteID: v.SiteID, FreeWindows: []spanView{},
				Detail: fmt.Sprintf("this door belongs to site %s, not %s", v.SiteID, req.siteID)})
		default:
			out = append(out, toDoorOptions(v))
		}
	}
	return out, nil
}

func toDoorOptions(v views.DoorAvailabilityView) doorOptions {
	door := doorOptions{DoorCode: v.DoorCode, Found: true, SiteID: v.SiteID, FreeWindows: make([]spanView, 0, len(v.FreeWindows))}
	for i, w := range v.FreeWindows {
		if i == maxFreeWindows {
			door.Truncated = true
			break
		}
		door.FreeWindows = append(door.FreeWindows, spanView{Start: w.Start.UTC(), End: w.End.UTC()})
	}
	return door
}

func optionsNotes(o appointmentOptions, found int) []string {
	notes := []string{
		"free windows respect the operating hours, the closures and the bookings; they do not know the clock (a window that starts in the past is refused at booking: window-in-past) " +
			"or the door's flow (a door that does not take the direction is refused at booking: door-flow-mismatch)",
	}
	if o.DoorsSource == doorsDiscovered {
		notes = append(notes, "no doorCodes were given: the doors are the ones this site's per-door hours, per-door closures and appointments in the window show; a door with none of these is not listed, name it in doorCodes")
		if found == 0 {
			notes = append(notes, "no door was found for this site and direction in the window; pass doorCodes to read a door")
		}
	}
	if found > maxDoors {
		notes = append(notes, fmt.Sprintf("%d doors were found, the first %d are read; pass doorCodes for the others", found, maxDoors))
	}
	if o.Carrier != nil && !o.Carrier.MayBook {
		notes = append(notes, "the carrier is SUSPENDED: a booking or reschedule naming its SCAC is refused (carrier-suspended); a person decides")
	}
	return notes
}

func nextStep(o appointmentOptions) string {
	if o.Carrier != nil && !o.Carrier.MayBook {
		return "do not book: the carrier is suspended; tell the person and stop"
	}
	return fmt.Sprintf("after a person confirmed one door and window: call %s with operation=book, a fresh idempotencyKey, the doorCode and a window inside one freeWindow "+
		"(on the %d-minute grid, at most %d minutes), plus the references the direction requires; to move an existing appointment use operation=reschedule",
		skillBookOrReschedule, o.Requirements.SlotGranularityMinutes, o.Requirements.MaxWindowMinutes)
}
