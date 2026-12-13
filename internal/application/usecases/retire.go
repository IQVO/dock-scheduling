package usecases

import (
	"context"
	"errors"
	"time"

	"github.com/claudioed/dock-scheduling/internal/application/ports"
	"github.com/claudioed/dock-scheduling/internal/application/views"
	"github.com/claudioed/dock-scheduling/internal/domain/dockappointment"
	"github.com/claudioed/dock-scheduling/internal/domain/shared"
)

// retireBatch bounds how many appointments one retirement pass rehomes; the
// rest are picked up by RunRetiredDoorPass (ADR 0017).
const retireBatch = 100

// retireDoor removes a door from the local copy and rehomes its future
// BOOKED appointments, in the caller's unit of work (ADR 0017). A door the
// copy does not hold as bookable (unknown, pending its zone, or a non-dock
// slot) is only removed. Otherwise the site's calendar lock is taken first,
// then the door lock: the order a closure takes, so two retirements of one
// site run one after the other instead of waiting on each other's doors. The
// door lock makes a booking that already read the door commit before the
// listing, and one that has not yet read it find the door gone.
func (s *Service) retireDoor(ctx context.Context, code string) error {
	door, err := shared.NewDoorCode(code)
	if err != nil {
		return s.d.Doors.RemoveDoor(ctx, code) // no appointment can name an invalid door code
	}
	known, err := s.d.Doors.Door(ctx, door)
	if err != nil {
		return err
	}
	if known == nil {
		return s.d.Doors.RemoveDoor(ctx, code)
	}
	if _, err := s.d.Calendars.GetForUpdate(ctx, known.Site); err != nil {
		return err
	}
	if err := s.d.Appointments.LockDoor(ctx, door); err != nil {
		return err
	}
	if err := s.d.Doors.RemoveDoor(ctx, code); err != nil {
		return err
	}
	active, err := s.d.Appointments.ListActiveOnDoor(ctx, door)
	if err != nil {
		return err
	}
	now := s.d.Clock.Now()
	done := 0
	for _, a := range active {
		if done == retireBatch {
			break
		}
		if !rehomeable(a, now) {
			continue
		}
		// Never wait on a row while holding door locks: a writer holding the row
		// may want one of them. A busy row is left for RunRetiredDoorPass.
		free, err := s.d.Appointments.TryLock(ctx, a.ID().String())
		if err != nil {
			return err
		}
		if !free {
			continue
		}
		if _, err := s.rehome(ctx, a.ID().String(), now); err != nil {
			return err
		}
		done++
	}
	return nil
}

// rehomeable says whether a retirement moves the appointment: only a BOOKED
// one whose window has not started and whose door no trailer docked at. A
// CHECKED_IN one, a started window, or a door set by the yard's dock fact
// (the trailer is physically there) stays; the yard's door facts settle it.
func rehomeable(a *dockappointment.DockAppointment, now time.Time) bool {
	return a.State() == dockappointment.Booked && !a.Window().Start().Before(now) && !a.DoorOverride()
}

// rehome moves one BOOKED appointment to the first door of its site (by door
// code) that takes the same window under the reschedule rules, the carrier
// rule aside (the service starts this move), or cancels it with DOOR_RETIRED
// when none does. It reports whether the appointment moved.
func (s *Service) rehome(ctx context.Context, id string, now time.Time) (bool, error) {
	a, err := s.d.Appointments.GetForUpdate(ctx, id)
	if err != nil {
		return false, err
	}
	doors, err := s.d.Doors.SiteDoors(ctx, a.SiteID())
	if err != nil {
		return false, err
	}
	w := a.Window()
	for _, d := range doors {
		_, err := s.reschedule(ctx, RescheduleCommand{
			AppointmentID: id, DoorCode: d.Code.String(), WindowStart: w.Start(), WindowEnd: w.End(), ExpectedVersion: a.Version(),
		}, false)
		if err == nil {
			return true, nil
		}
		if !isRefusal(err) {
			return false, err
		}
	}
	a, err = s.d.Appointments.GetForUpdate(ctx, id) // a refused attempt may have changed the loaded copy
	if err != nil {
		return false, err
	}
	loaded := a.Version()
	events, err := a.Cancel(dockappointment.DoorRetired, now)
	if err != nil {
		return false, err
	}
	return false, s.saveAndPublish(ctx, a, loaded, events)
}

// RunRetiredDoorPass rehomes, each in its own unit of work, the future BOOKED
// appointments still on a door the local copy no longer holds: the ones a
// retirement left beyond its batch, and any booked before a retirement that
// predates this rule. It runs with the no-show sweep and is idempotent.
func (s *Service) RunRetiredDoorPass(ctx context.Context) (views.SweepResult, error) {
	now := s.d.Clock.Now()
	ids, err := s.d.Appointments.ListBookedOnRetiredDoors(ctx, now, retireBatch)
	if err != nil {
		return views.SweepResult{}, err
	}
	res := views.SweepResult{AppointmentIDs: []string{}, RanAt: now}
	var firstErr error
	for _, id := range ids {
		err := s.rehomeLeftover(ctx, id, now)
		if err != nil && firstErr == nil {
			firstErr = err
		}
		if err == nil {
			res.AppointmentIDs = append(res.AppointmentIDs, id)
		}
	}
	res.Count = len(res.AppointmentIDs)
	return res, firstErr
}

// rehomeLeftover rehomes one listed appointment in its own unit of work,
// unless it moved on or its door came back since the listing. The site's
// calendar lock is taken before the row lock, the order retireDoor takes.
func (s *Service) rehomeLeftover(ctx context.Context, id string, now time.Time) error {
	return s.d.UoW.Do(ctx, func(ctx context.Context) error {
		peek, err := s.d.Appointments.Get(ctx, id)
		if errors.Is(err, ports.ErrNotFound) {
			return nil
		}
		if err != nil {
			return err
		}
		if _, err := s.d.Calendars.GetForUpdate(ctx, peek.SiteID()); err != nil {
			return err
		}
		a, err := s.d.Appointments.GetForUpdate(ctx, id)
		if err != nil {
			return err
		}
		if !rehomeable(a, now) {
			return nil
		}
		if d, err := s.d.Doors.Door(ctx, a.DoorCode()); err != nil || d != nil {
			return err
		}
		_, err = s.rehome(ctx, id, now)
		return err
	})
}
