package usecases

import (
	"context"
	"errors"
	"time"

	"github.com/claudioed/dock-scheduling/internal/application/views"
	"github.com/claudioed/dock-scheduling/internal/domain/carrier"
	"github.com/claudioed/dock-scheduling/internal/domain/dockappointment"
	"github.com/claudioed/dock-scheduling/internal/domain/dockcalendar"
	"github.com/claudioed/dock-scheduling/internal/domain/dockplan"
	"github.com/claudioed/dock-scheduling/internal/domain/shared"
)

// PlanTTL is how long a proposed plan can be applied: a person approves it
// within the shift or it goes stale (the calendar moves on).
const PlanTTL = time.Hour

// Plan search horizon: a slot may start up to this many hours after the
// appointment's own earliest start (its window start, or now when later).
const (
	DefaultPlanHorizonHours = 72
	MaxPlanHorizonHours     = 336 // the 14 days GetDoorAvailability answers
	// MaxPlanSlot pads the availability range so a slot that starts at the
	// horizon still fits: the longest window an appointment can have.
	MaxPlanSlot = dockappointment.HardMaxWindow
)

// ErrInvalidPlanRequest marks a plan request the use case refuses before it
// reads the calendar: neither a closure nor a door and window, both, a window
// that does not end after it starts or runs over 14 days, a horizon out of range.
var ErrInvalidPlanRequest = errors.New("a reschedule plan needs a closure id, or a door with a from and a to (at most 14 days), and a horizon of 1..336 hours")

// ProposePlanCommand is ProposeReschedulePlan: the closed door and window, or
// the id of a scheduled closure of the site; HorizonHours 0 = the default.
type ProposePlanCommand struct {
	SiteID       string
	DoorCode     string
	From         time.Time
	To           time.Time
	ClosureID    string
	HorizonHours int
}

// trigger is what a capacity-drop plan is about, resolved from the command.
func (s *Service) resolveTrigger(cal *dockcalendar.DockCalendar, cmd ProposePlanCommand) (dockplan.Trigger, error) {
	if cmd.HorizonHours < 0 || cmd.HorizonHours > MaxPlanHorizonHours {
		return dockplan.Trigger{}, ErrInvalidPlanRequest
	}
	if cmd.ClosureID != "" {
		if cmd.DoorCode != "" || !cmd.From.IsZero() || !cmd.To.IsZero() {
			return dockplan.Trigger{}, ErrInvalidPlanRequest
		}
		for _, k := range cal.Closures() {
			if k.ID != cmd.ClosureID {
				continue
			}
			if k.Lifted {
				return dockplan.Trigger{}, dockcalendar.ErrClosureAlreadyLifted
			}
			return dockplan.Trigger{Door: k.Door, From: k.From, To: k.To, ClosureID: k.ID}, nil
		}
		return dockplan.Trigger{}, dockcalendar.ErrUnknownClosure
	}
	door, err := shared.NewDoorCode(cmd.DoorCode)
	if err != nil {
		return dockplan.Trigger{}, err
	}
	if !cmd.To.After(cmd.From) || cmd.To.Sub(cmd.From) > MaxAvailabilityRange {
		return dockplan.Trigger{}, ErrInvalidPlanRequest
	}
	return dockplan.Trigger{Door: door, From: cmd.From.UTC(), To: cmd.To.UTC()}, nil
}

// ProposeReschedulePlan answers a door closure with ONE stored plan: for every
// active appointment of the door inside the closed window, the earliest valid
// slot on any door of the site that takes its direction (found with the
// calendar's own availability and the same booking rules), and the list of
// those that cannot be placed, with the reason. It changes no appointment and
// no calendar: the only thing written is the plan row. When nothing is
// affected it answers a NO_ACTION view and stores nothing.
func (s *Service) ProposeReschedulePlan(ctx context.Context, cmd ProposePlanCommand) (views.PlanView, error) {
	var out views.PlanView
	err := s.d.UoW.Do(ctx, func(ctx context.Context) error {
		site, err := shared.NewSiteID(cmd.SiteID)
		if err != nil {
			return err
		}
		cal, err := s.d.Calendars.Get(ctx, site)
		if err != nil {
			return err
		}
		trig, err := s.resolveTrigger(cal, cmd)
		if err != nil {
			return err
		}
		door, err := s.d.Doors.Door(ctx, trig.Door)
		if err != nil {
			return err
		}
		if door == nil || door.Site != site {
			return dockappointment.ErrUnknownDoor
		}
		affected, err := s.affectedBy(ctx, site, trig)
		if err != nil {
			return err
		}
		if len(affected) == 0 {
			out = noActionView(site, dockplan.CapacityDrop, &trig, "no active appointment of the door overlaps the window: nothing to reschedule")
			return nil
		}
		now := s.d.Clock.Now()
		horizon := time.Duration(cmd.HorizonHours) * time.Hour
		if horizon == 0 {
			horizon = DefaultPlanHorizonHours * time.Hour
		}
		busy := dockcalendar.Span{Start: trig.From, End: trig.To, Kind: dockcalendar.KindClosure, Ref: "closing"}
		lanes, err := s.lanesOf(ctx, site, cal, now, searchEnd(affected, now, horizon), &laneBlock{door: trig.Door, span: busy})
		if err != nil {
			return err
		}
		return s.storePlan(ctx, site, dockplan.CapacityDrop, trig, cal, planInput{subjects: affected, lanes: lanes, now: now, horizon: horizon}, &out)
	})
	return out, err
}

// searchEnd is the end of the range the lanes are read for: the horizon after
// the latest moment any subject can start looking (its window start or now).
func searchEnd(subjects []dockplan.Subject, now time.Time, horizon time.Duration) time.Time {
	latest := now
	for _, s := range subjects {
		if s.Start.After(latest) {
			latest = s.Start
		}
	}
	return latest.Add(horizon).Add(MaxPlanSlot)
}

// affectedBy loads the active appointments of the trigger's door that overlap
// its window, as planner subjects (suspended carriers marked).
func (s *Service) affectedBy(ctx context.Context, site shared.SiteID, trig dockplan.Trigger) ([]dockplan.Subject, error) {
	bookings, err := s.d.Appointments.ActiveBookings(ctx, site, trig.Door)
	if err != nil {
		return nil, err
	}
	var out []dockplan.Subject
	for _, b := range bookings {
		if !b.Start.Before(trig.To) || !trig.From.Before(b.End) {
			continue
		}
		subj, err := s.subjectOf(ctx, b.AppointmentID)
		if err != nil {
			return nil, err
		}
		out = append(out, subj)
	}
	return out, nil
}

// subjectOf reads one appointment as a planner subject.
func (s *Service) subjectOf(ctx context.Context, id string) (dockplan.Subject, error) {
	a, err := s.d.Appointments.Get(ctx, id)
	if err != nil {
		return dockplan.Subject{}, err
	}
	return s.subjectFrom(ctx, id, a)
}

// subjectFrom reads a loaded appointment as a planner subject.
func (s *Service) subjectFrom(ctx context.Context, id string, a *dockappointment.DockAppointment) (dockplan.Subject, error) {
	w := a.Window()
	subj := dockplan.Subject{ID: id, Version: a.Version(), State: a.State(), Direction: a.Direction(), Door: a.DoorCode(), Start: w.Start(), End: w.End()}
	switch err := s.checkCarrierMayBook(ctx, a.Carrier().SCAC()); {
	case err == nil:
	case errors.Is(err, carrier.ErrCarrierSuspended):
		subj.CarrierSuspended = true
	default:
		return dockplan.Subject{}, err
	}
	return subj, nil
}

// laneBlock is a span a lane must treat as busy on top of its calendar (the
// window of a closure that is about to be scheduled).
type laneBlock struct {
	door shared.DoorCode
	span dockcalendar.Span
}

// lanesOf builds one planner lane per door of the site: the free windows the
// calendar's Availability reports inside [from, to), with every active
// appointment of the door (the ones being moved included: a plan never counts
// on a slot another row of it has not yet left) and block as busy.
func (s *Service) lanesOf(ctx context.Context, site shared.SiteID, cal *dockcalendar.DockCalendar, from, to time.Time, block *laneBlock) ([]dockplan.Lane, error) {
	doors, err := s.d.Doors.SiteDoors(ctx, site)
	if err != nil {
		return nil, err
	}
	lanes := make([]dockplan.Lane, 0, len(doors))
	for _, d := range doors {
		active, err := s.d.Appointments.ListActiveOnDoor(ctx, d.Code)
		if err != nil {
			return nil, err
		}
		spans := make([]dockcalendar.Span, 0, len(active)+1)
		for _, a := range active {
			w := a.Window()
			spans = append(spans, dockcalendar.Span{Start: w.Start(), End: w.End(), Ref: a.ID().String()})
		}
		if block != nil && block.door == d.Code {
			spans = append(spans, block.span)
		}
		free, _ := cal.Availability(d.Code, from, to, spans, 0)
		lanes = append(lanes, dockplan.Lane{Door: d.Code, Flow: d.Flow, Free: free})
	}
	return lanes, nil
}

// planInput is what a proposal is made of: the appointments to place on the
// lanes, the ones to propose no-show for, the instant and the search horizon.
type planInput struct {
	subjects []dockplan.Subject
	noShows  []dockplan.Subject
	lanes    []dockplan.Lane
	now      time.Time
	horizon  time.Duration
}

// storePlan runs the planner and stores its proposal as one plan row set.
func (s *Service) storePlan(ctx context.Context, site shared.SiteID, kind dockplan.Kind, trig dockplan.Trigger, cal *dockcalendar.DockCalendar, in planInput, out *views.PlanView) error {
	prop := dockplan.Propose(dockplan.Request{Subjects: in.subjects, Lanes: in.lanes, Now: in.now, Granularity: cal.Settings().Granularity(), Horizon: in.horizon})
	plan, err := dockplan.New(s.d.PlanIDs.NewPlanID(), site.String(), kind, trig, rowsOf(prop, in.noShows), in.now, PlanTTL)
	if err != nil {
		return err
	}
	if err := s.d.Plans.Insert(ctx, plan); err != nil {
		return err
	}
	*out = toPlanView(plan, in.now)
	return nil
}

// rowsOf numbers the proposal: the placements first (the apply order), then
// the no-show rows, then what could not be placed.
func rowsOf(p dockplan.Proposal, noShows []dockplan.Subject) []dockplan.Row {
	rows := make([]dockplan.Row, 0, len(p.Placements)+len(noShows)+len(p.Refusals))
	for _, pl := range p.Placements {
		rows = append(rows, dockplan.Row{
			Position: len(rows) + 1, AppointmentID: pl.Subject.ID, ExpectedVersion: pl.Subject.Version, Action: dockplan.Reschedule,
			FromDoor: pl.Subject.Door, FromStart: pl.Subject.Start, FromEnd: pl.Subject.End, ToDoor: pl.Door, ToStart: pl.Start, ToEnd: pl.End,
		})
	}
	for _, n := range noShows {
		rows = append(rows, dockplan.Row{
			Position: len(rows) + 1, AppointmentID: n.ID, ExpectedVersion: n.Version, Action: dockplan.MarkNoShow,
			FromDoor: n.Door, FromStart: n.Start, FromEnd: n.End,
		})
	}
	for _, r := range p.Refusals {
		rows = append(rows, dockplan.Row{
			Position: len(rows) + 1, AppointmentID: r.Subject.ID, ExpectedVersion: r.Subject.Version, Action: dockplan.Unplaced,
			FromDoor: r.Subject.Door, FromStart: r.Subject.Start, FromEnd: r.Subject.End, Reason: r.Reason,
		})
	}
	return rows
}

// GetReschedulePlan returns a stored plan with the status it reads as now.
func (s *Service) GetReschedulePlan(ctx context.Context, id string) (views.PlanView, error) {
	if err := dockplan.CheckID(id); err != nil {
		return views.PlanView{}, err
	}
	p, err := s.d.Plans.Get(ctx, id)
	if err != nil {
		return views.PlanView{}, err
	}
	return toPlanView(p, s.d.Clock.Now()), nil
}

// noActionView is the answer when nothing is affected: no plan id, nothing stored.
func noActionView(site shared.SiteID, kind dockplan.Kind, trig *dockplan.Trigger, note string) views.PlanView {
	v := views.PlanView{SiteID: site.String(), Kind: string(kind), Status: "NO_ACTION", Rows: []views.PlanRowView{}, Note: note}
	if trig != nil && trig.Door != "" {
		v.Trigger = triggerView(*trig)
	}
	return v
}

func triggerView(t dockplan.Trigger) *views.PlanTriggerView {
	return &views.PlanTriggerView{DoorCode: t.Door.String(), From: t.From, To: t.To, ClosureID: t.ClosureID}
}

func toPlanView(p *dockplan.Plan, now time.Time) views.PlanView {
	v := views.PlanView{
		PlanID: p.ID(), SiteID: p.SiteID().String(), Kind: string(p.Kind()), Status: string(p.EffectiveStatus(now)),
		CreatedAt: p.CreatedAt(), ExpiresAt: p.ExpiresAt(), Version: p.Version(), Rows: []views.PlanRowView{},
	}
	if t := p.Trigger(); t.Door != "" {
		v.Trigger = triggerView(t)
	}
	if t := p.AppliedAt(); !t.IsZero() {
		v.AppliedAt = &t
	}
	for _, r := range p.Rows() {
		row := views.PlanRowView{
			Position: r.Position, AppointmentID: r.AppointmentID, ExpectedVersion: r.ExpectedVersion, Action: string(r.Action),
			FromDoorCode: r.FromDoor.String(), FromWindowStart: r.FromStart, FromWindowEnd: r.FromEnd, Reason: string(r.Reason), Status: string(r.Status), Outcome: r.Outcome,
		}
		if r.Action == dockplan.Reschedule {
			start, end := r.ToStart, r.ToEnd
			row.ToDoorCode, row.ToWindowStart, row.ToWindowEnd = r.ToDoor.String(), &start, &end
		}
		v.Rows = append(v.Rows, row)
	}
	v.Summary = summarise(v.Rows)
	return v
}

func summarise(rows []views.PlanRowView) views.PlanSummaryView {
	sum := views.PlanSummaryView{Rows: len(rows)}
	for _, r := range rows {
		switch dockplan.Action(r.Action) {
		case dockplan.Reschedule:
			sum.Reschedule++
		case dockplan.Unplaced:
			sum.Unplaced++
		case dockplan.MarkNoShow:
			sum.NoShow++
		}
		switch dockplan.RowStatus(r.Status) {
		case dockplan.RowApplied:
			sum.Applied++
		case dockplan.RowFailed:
			sum.Failed++
		case dockplan.RowSkipped:
			sum.Skipped++
		}
	}
	return sum
}
