package usecases

import (
	"context"
	"errors"
	"slices"
	"time"

	"github.com/claudioed/dock-scheduling/internal/application/repository"
	"github.com/claudioed/dock-scheduling/internal/application/views"
	"github.com/claudioed/dock-scheduling/internal/domain/carrier"
	"github.com/claudioed/dock-scheduling/internal/domain/dockappointment"
	"github.com/claudioed/dock-scheduling/internal/domain/dockbriefing"
	"github.com/claudioed/dock-scheduling/internal/domain/dockcalendar"
	"github.com/claudioed/dock-scheduling/internal/domain/shared"
)

// BriefingListCap bounds every list of a briefing; the counts stay exact.
const BriefingListCap = 50

// MaxBriefingRange is the longest day a briefing covers (a day of 25 hours when
// the clocks go back).
const MaxBriefingRange = 25 * time.Hour

// BriefingQuery is GetDockBriefing: a site and the day as the half-open range
// [From, To), carrying the site's time zone in its location.
type BriefingQuery struct {
	SiteID string
	From   time.Time
	To     time.Time
}

// ErrInvalidBriefingQuery marks a briefing range the use case refuses: it does
// not end after it starts, or it is longer than a day of 25 hours.
var ErrInvalidBriefingQuery = errors.New("a dock briefing covers one day: a range that ends after it starts, at most 25 hours")

// The reasons a briefing lists an appointment under missing references.
const (
	// ReasonUnknownASN: an inbound visit covers an ASN the local copy does not know or that inbound-receiving cancelled.
	ReasonUnknownASN = "UNKNOWN_OR_CANCELLED_ASN"
	// ReasonMissingOutboundRef: an outbound visit has no shipment reference and no cpt id the schedule knows.
	ReasonMissingOutboundRef = "MISSING_OUTBOUND_REFERENCE"
)

// GetDockBriefing answers what a dock planner looks at before a shift, for one
// site and day, in one read: the hours with more appointments than doors that
// can take them, the BOOKED appointments whose references no longer pass the
// booking rule, the at-risk arrivals (the listing behind list_at_risk_appointments)
// and the suspended carriers that still hold BOOKED appointments. It changes
// nothing and reads only the repositories and local copies.
func (s *Service) GetDockBriefing(ctx context.Context, q BriefingQuery) (views.BriefingView, error) {
	site, err := shared.NewSiteID(q.SiteID)
	if err != nil {
		return views.BriefingView{}, err
	}
	if !q.To.After(q.From) || q.To.Sub(q.From) > MaxBriefingRange {
		return views.BriefingView{}, ErrInvalidBriefingQuery
	}
	cal, err := s.d.Calendars.Get(ctx, site)
	if err != nil {
		return views.BriefingView{}, err
	}
	day, err := s.appointmentsOfDay(ctx, site, q)
	if err != nil {
		return views.BriefingView{}, err
	}
	out := views.BriefingView{SiteID: site.String(), From: q.From, To: q.To, GeneratedAt: s.d.Clock.Now()}
	if out.OverbookedHours, err = s.overbookedHours(ctx, site, cal, q, day); err != nil {
		return views.BriefingView{}, err
	}
	booked := slices.DeleteFunc(slices.Clone(day), func(a *dockappointment.DockAppointment) bool { return a.State() != dockappointment.Booked })
	if out.MissingReferences, err = s.missingReferences(ctx, site, booked); err != nil {
		return views.BriefingView{}, err
	}
	atRisk, err := s.ListAppointments(ctx, repository.AppointmentFilter{SiteID: site.String(), State: string(dockappointment.Booked), AtRiskOnly: true, From: q.From, To: q.To}, MaxListLimit, "")
	if err != nil {
		return views.BriefingView{}, err
	}
	out.AtRisk = atRiskRows(atRisk)
	if out.SuspendedCarriers, err = s.suspendedHolding(ctx, booked); err != nil {
		return views.BriefingView{}, err
	}
	out.Counts = views.BriefingCountsView{
		Appointments: len(day), OverbookedHours: len(out.OverbookedHours), MissingReferences: len(out.MissingReferences),
		AtRisk: len(out.AtRisk), SuspendedCarriers: len(out.SuspendedCarriers),
	}
	out.Truncated = atRisk.NextCursor != ""
	out.OverbookedHours, out.Truncated = capList(out.OverbookedHours, out.Truncated)
	out.MissingReferences, out.Truncated = capList(out.MissingReferences, out.Truncated)
	out.AtRisk, out.Truncated = capList(out.AtRisk, out.Truncated)
	out.SuspendedCarriers, out.Truncated = capList(out.SuspendedCarriers, out.Truncated)
	return out, nil
}

// capList cuts a list at BriefingListCap, remembering that something was cut.
func capList[T any](rows []T, truncated bool) ([]T, bool) {
	if len(rows) > BriefingListCap {
		return rows[:BriefingListCap], true
	}
	return rows, truncated
}

// appointmentsOfDay lists the active (BOOKED, CHECKED_IN) appointments of the
// site whose window overlaps the day, ordered by window start.
func (s *Service) appointmentsOfDay(ctx context.Context, site shared.SiteID, q BriefingQuery) ([]*dockappointment.DockAppointment, error) {
	filter := repository.AppointmentFilter{SiteID: site.String(), From: q.From, To: q.To}
	var out []*dockappointment.DockAppointment
	var after *repository.AppointmentAfter
	for {
		page, err := s.d.Appointments.ListPage(ctx, filter, after, MaxListLimit)
		if err != nil {
			return nil, err
		}
		for _, a := range page {
			if st := a.State(); st == dockappointment.Booked || st == dockappointment.CheckedIn {
				out = append(out, a)
			}
		}
		if len(page) < MaxListLimit {
			return out, nil
		}
		last := page[len(page)-1]
		after = &repository.AppointmentAfter{WindowStart: last.Window().Start(), ID: last.ID().String()}
	}
}

// overbookedHours hands the calendar's closed spans of every door and the
// windows of the day to the pure counting.
func (s *Service) overbookedHours(ctx context.Context, site shared.SiteID, cal *dockcalendar.DockCalendar, q BriefingQuery, day []*dockappointment.DockAppointment) ([]views.OverbookedHourView, error) {
	doors, err := s.d.Doors.SiteDoors(ctx, site)
	if err != nil {
		return nil, err
	}
	lanes := make([]dockbriefing.Door, 0, len(doors))
	for _, d := range doors {
		_, busy := cal.Availability(d.Code, q.From, q.To, nil, 0)
		lane := dockbriefing.Door{Code: d.Code}
		for _, b := range busy {
			if b.Kind == dockcalendar.KindClosure || b.Kind == dockcalendar.KindOutOfHours {
				lane.Closed = append(lane.Closed, dockbriefing.Span{Start: b.Start, End: b.End})
			}
		}
		lanes = append(lanes, lane)
	}
	visits := make([]dockbriefing.Span, 0, len(day))
	for _, a := range day {
		visits = append(visits, dockbriefing.Span{Start: a.Window().Start(), End: a.Window().End()})
	}
	hours := dockbriefing.Overbooked(q.From, q.To, lanes, visits)
	out := make([]views.OverbookedHourView, 0, len(hours))
	for _, h := range hours {
		out = append(out, views.OverbookedHourView{From: h.Start, To: h.End, Appointments: h.Appointments, OpenDoors: h.OpenDoors})
	}
	return out, nil
}

// missingReferences runs the booking rule (References.Check) over the BOOKED
// appointments against the local copies as they are now.
func (s *Service) missingReferences(ctx context.Context, site shared.SiteID, booked []*dockappointment.DockAppointment) ([]views.MissingReferenceView, error) {
	known, err := s.knownReferences(ctx, site, booked)
	if err != nil {
		return nil, err
	}
	out := []views.MissingReferenceView{}
	var refs dockappointment.References
	for _, a := range booked {
		if err := refs.Check(a, known); err != nil {
			out = append(out, missingReference(a, err, known))
		}
	}
	return out, nil
}

// knownReferences reads the ASN statuses and the cpt ids the appointments
// name: one read of each local copy.
func (s *Service) knownReferences(ctx context.Context, site shared.SiteID, booked []*dockappointment.DockAppointment) (dockappointment.KnownRefs, error) {
	var asns, cpts []string
	for _, a := range booked {
		switch {
		case a.Direction() == shared.Inbound:
			asns = append(asns, a.ASNNumbers()...)
		case a.CPTID() != "":
			cpts = append(cpts, a.CPTID())
		}
	}
	known := dockappointment.KnownRefs{}
	var err error
	if len(asns) > 0 {
		if known.ASNs, err = s.d.Asns.Statuses(ctx, asns); err != nil {
			return known, err
		}
	}
	if len(cpts) > 0 {
		known.CPTs, err = s.d.Cutoffs.Known(ctx, site, cpts)
	}
	return known, err
}

// missingReference is the row of one appointment the booking rule refused.
func missingReference(a *dockappointment.DockAppointment, err error, known dockappointment.KnownRefs) views.MissingReferenceView {
	row := views.MissingReferenceView{
		AppointmentID: a.ID().String(), DoorCode: a.DoorCode().String(), Direction: string(a.Direction()), CarrierSCAC: a.Carrier().SCAC(),
		WindowStart: a.Window().Start(), WindowEnd: a.Window().End(), Detail: []string{},
	}
	if errors.Is(err, dockappointment.ErrUnknownAsn) {
		row.Reason = ReasonUnknownASN
		for _, n := range a.ASNNumbers() {
			if known.ASNs[n] != dockappointment.AsnRegistered {
				row.Detail = append(row.Detail, n)
			}
		}
		return row
	}
	row.Reason = ReasonMissingOutboundRef
	if a.CPTID() != "" {
		row.Detail = append(row.Detail, a.CPTID())
	}
	return row
}

func atRiskRows(page views.AppointmentPage) []views.BriefingAppointmentView {
	out := make([]views.BriefingAppointmentView, 0, len(page.Items))
	for _, a := range page.Items {
		row := briefingAppointment(a)
		if a.Eta != nil {
			at := a.Eta.EtaAt
			row.EtaAt = &at
		}
		out = append(out, row)
	}
	return out
}

func briefingAppointment(a views.AppointmentView) views.BriefingAppointmentView {
	return views.BriefingAppointmentView{
		AppointmentID: a.AppointmentID, DoorCode: a.DoorCode, Direction: a.Direction, CarrierSCAC: a.CarrierSCAC,
		WindowStart: a.WindowStart, WindowEnd: a.WindowEnd, AtRiskCause: a.AtRiskCause,
	}
}

// suspendedHolding lists the suspended carriers of the registry that still
// hold one of the BOOKED appointments of the day, by SCAC.
func (s *Service) suspendedHolding(ctx context.Context, booked []*dockappointment.DockAppointment) ([]views.SuspendedCarrierView, error) {
	holding := map[string][]views.BriefingAppointmentView{}
	for _, a := range booked {
		if scac := a.Carrier().SCAC(); scac != "" {
			holding[scac] = append(holding[scac], briefingAppointment(toView(a)))
		}
	}
	out := []views.SuspendedCarrierView{}
	if len(holding) == 0 {
		return out, nil
	}
	var after string
	for {
		page, err := s.d.Carriers.ListPage(ctx, repository.CarrierFilter{Status: string(carrier.Suspended)}, after, MaxListLimit)
		if err != nil {
			return nil, err
		}
		for _, c := range page {
			rows, ok := holding[c.SCAC().String()]
			if !ok {
				continue
			}
			v := toCarrierView(c)
			out = append(out, views.SuspendedCarrierView{SCAC: v.SCAC, Name: v.Name, SuspensionReason: v.SuspensionReason, SuspendedAt: v.SuspendedAt, Appointments: rows})
		}
		if len(page) < MaxListLimit {
			return out, nil
		}
		after = page[len(page)-1].SCAC().String()
	}
}
