package usecases

import (
	"context"
	"time"

	"github.com/claudioed/dock-scheduling/internal/application/repository"
	"github.com/claudioed/dock-scheduling/internal/application/views"
	"github.com/claudioed/dock-scheduling/internal/domain/dockappointment"
	"github.com/claudioed/dock-scheduling/internal/domain/dockcalendar"
	"github.com/claudioed/dock-scheduling/internal/domain/dockplan"
	"github.com/claudioed/dock-scheduling/internal/domain/shared"
)

// lateLookback bounds how far back a BOOKED appointment that never arrived is
// looked for: older ones are the business of the no-show sweep.
const lateLookback = 7 * 24 * time.Hour

// LateArrivalCommand is ProposeLateArrivalActions; HorizonHours 0 = the default.
type LateArrivalCommand struct {
	SiteID       string
	HorizonHours int
}

// policyOf is the late-arrival policy of a site's settings.
func policyOf(s dockcalendar.Settings) dockplan.Policy {
	return dockplan.Policy{Grace: s.LateArrivalGrace(), NoShowAfter: s.NoShowAfter()}
}

// ProposeLateArrivalActions applies the opt-in late-arrival policy of a site
// (ADR 0016, YF-33) to the BOOKED appointments that have not arrived, and
// stores ONE plan: inside the grace the next valid slot (as in a capacity-drop
// plan), from the no-show instant a MARK_NO_SHOW row that frees the capacity.
// It changes no appointment: moving or marking no-show happens only when a
// person approves the plan and apply_reschedule_plan runs it. With the policy
// OFF (the default) or nothing late it answers NO_ACTION and stores nothing.
func (s *Service) ProposeLateArrivalActions(ctx context.Context, cmd LateArrivalCommand) (views.PlanView, error) {
	var out views.PlanView
	err := s.d.UoW.Do(ctx, func(ctx context.Context) error {
		if cmd.HorizonHours < 0 || cmd.HorizonHours > MaxPlanHorizonHours {
			return ErrInvalidPlanRequest
		}
		site, err := shared.NewSiteID(cmd.SiteID)
		if err != nil {
			return err
		}
		cal, err := s.d.Calendars.Get(ctx, site)
		if err != nil {
			return err
		}
		policy := policyOf(cal.Settings())
		if !policy.Enabled() {
			out = noActionView(site, dockplan.LateArrival, nil, "the late-arrival policy is OFF for this site (lateArrivalGraceMinutes is 0): nothing to propose")
			return nil
		}
		now := s.d.Clock.Now()
		inGrace, noShows, err := s.lateAppointments(ctx, site, policy, now)
		if err != nil {
			return err
		}
		if len(inGrace)+len(noShows) == 0 {
			out = noActionView(site, dockplan.LateArrival, nil, "no BOOKED appointment of the site is late under the policy: nothing to propose")
			return nil
		}
		horizon := time.Duration(cmd.HorizonHours) * time.Hour
		if horizon == 0 {
			horizon = DefaultPlanHorizonHours * time.Hour
		}
		var lanes []dockplan.Lane
		if len(inGrace) > 0 {
			if lanes, err = s.lanesOf(ctx, site, cal, now, searchEnd(inGrace, now, horizon), nil); err != nil {
				return err
			}
		}
		return s.storePlan(ctx, site, dockplan.LateArrival, dockplan.Trigger{}, cal, planInput{subjects: inGrace, noShows: noShows, lanes: lanes, now: now, horizon: horizon}, &out)
	})
	return out, err
}

// lateAppointments reads the BOOKED appointments of the site whose window
// started and sorts them by the verdict of the policy: the ones still inside
// the grace and the ones past the no-show instant.
func (s *Service) lateAppointments(ctx context.Context, site shared.SiteID, policy dockplan.Policy, now time.Time) (inGrace, noShows []dockplan.Subject, err error) {
	filter := repository.AppointmentFilter{SiteID: site.String(), State: string(dockappointment.Booked), From: now.Add(-lateLookback), To: now}
	var after *repository.AppointmentAfter
	for {
		page, err := s.d.Appointments.ListPage(ctx, filter, after, MaxListLimit)
		if err != nil {
			return nil, nil, err
		}
		for _, a := range page {
			verdict := policy.Classify(a.Window().Start(), now)
			if verdict != dockplan.InGrace && verdict != dockplan.NoShow {
				continue
			}
			subj, err := s.subjectFrom(ctx, a.ID().String(), a)
			if err != nil {
				return nil, nil, err
			}
			if verdict == dockplan.InGrace {
				inGrace = append(inGrace, subj)
			} else {
				noShows = append(noShows, subj)
			}
		}
		if len(page) < MaxListLimit {
			return inGrace, noShows, nil
		}
		last := page[len(page)-1]
		after = &repository.AppointmentAfter{WindowStart: last.Window().Start(), ID: last.ID().String()}
	}
}
