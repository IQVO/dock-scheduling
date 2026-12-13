//go:build integration

package postgres_test

import (
	"context"
	"errors"
	"sync"
	"testing"
	"time"

	"github.com/jackc/pgx/v5/pgxpool"

	"github.com/claudioed/dock-scheduling/internal/adapters/outbound/memory"
	"github.com/claudioed/dock-scheduling/internal/adapters/outbound/postgres"
	"github.com/claudioed/dock-scheduling/internal/application/ports"
	"github.com/claudioed/dock-scheduling/internal/application/usecases"
	"github.com/claudioed/dock-scheduling/internal/domain/dockappointment"
	"github.com/claudioed/dock-scheduling/internal/domain/shared"
	"github.com/claudioed/dock-scheduling/internal/testing/pgtest"
)

// This file proves a retirement commits on the first attempt against the
// writers that take an appointment row and then a door (a reschedule, a dock
// fact), and the retired-door pass against a retirement (ADR 0017): neither
// side ever waits for a lock the other holds while holding one it wants.

// meet lets two transactions reach a point together (or go on after 3s,
// when the other is rightly blocked on a lock taken before that point).
type meet struct {
	aReady, bReady chan struct{}
	onceA, onceB   sync.Once
}

func newMeet() *meet { return &meet{aReady: make(chan struct{}), bReady: make(chan struct{})} }
func (m *meet) a()   { m.onceA.Do(func() { close(m.aReady) }); waitOr(m.bReady) }
func (m *meet) b()   { m.onceB.Do(func() { close(m.bReady) }); waitOr(m.aReady) }

func waitOr(c chan struct{}) {
	select {
	case <-c:
	case <-time.After(3 * time.Second):
	}
}

// pauseBeforeRow holds the retirement right before it takes the row of id
// (TryLock, or a waiting row lock), once.
type pauseBeforeRow struct {
	ports.AppointmentRepo
	m    *meet
	id   string
	once sync.Once
}

func (p *pauseBeforeRow) pause(id string) {
	if id == p.id {
		p.once.Do(p.m.a)
	}
}

func (p *pauseBeforeRow) TryLock(ctx context.Context, id string) (bool, error) {
	p.pause(id)
	return p.AppointmentRepo.TryLock(ctx, id)
}

func (p *pauseBeforeRow) GetForUpdate(ctx context.Context, id string) (*dockappointment.DockAppointment, error) {
	p.pause(id)
	return p.AppointmentRepo.GetForUpdate(ctx, id)
}

// pauseAroundDoor holds a writer once, right before (or right after) it
// takes the lock of door.
type pauseAroundDoor struct {
	ports.AppointmentRepo
	side  func()
	door  shared.DoorCode
	after bool
	once  sync.Once
}

func (p *pauseAroundDoor) LockDoor(ctx context.Context, d shared.DoorCode) error {
	if !p.after && d == p.door {
		p.once.Do(p.side)
	}
	err := p.AppointmentRepo.LockDoor(ctx, d)
	if p.after && d == p.door {
		p.once.Do(p.side)
	}
	return err
}

func lockOrderSvc(p *pgxpool.Pool, repo ports.AppointmentRepo, now time.Time) *usecases.Service {
	return usecases.New(usecases.Deps{
		Appointments: repo, Calendars: postgres.NewCalendarRepo(p), Carriers: postgres.NewCarrierRepo(p), Doors: postgres.NewDoorStore(p),
		Asns: postgres.NewAsnStore(p), Cutoffs: postgres.NewCutoffStore(p), Processed: postgres.NewProcessedEventRepo(p),
		Events: postgres.NewOutboxPublisher(p), Metrics: &memory.Metrics{}, IDs: &seqIDs{}, Clock: atClock{now: now}, UoW: postgres.NewUnitOfWork(p),
	})
}

type booking struct {
	door, asn string
	start     time.Time
}

// lockOrderSite seeds site WH1 with the given doors and bookings (2 hours
// each, appointment ids in order) and answers the clock, 06:00.
func lockOrderSite(t *testing.T, doorCodes []string, bookings []booking) (*pgxpool.Pool, time.Time) {
	t.Helper()
	pool := pgtest.NewPool(t)
	ctx := context.Background()
	at8 := time.Date(2030, 1, 7, 8, 0, 0, 0, time.UTC)
	doors := postgres.NewDoorStore(pool)
	must := func(err error) {
		if err != nil {
			t.Fatal(err)
		}
	}
	must(doors.UpsertZone(ctx, "zone-1", "WH1"))
	for _, d := range doorCodes {
		must(doors.UpsertDoor(ctx, d, "zone-1", shared.FlowBoth, ""))
	}
	plain := lockOrderSvc(pool, postgres.NewAppointmentRepo(pool), at8.Add(-2*time.Hour))
	for _, b := range bookings {
		must(postgres.NewAsnStore(pool).Register(ctx, b.asn, at8))
		_, err := plain.BookAppointment(ctx, usecases.BookCommand{
			DoorCode: b.door, Direction: "INBOUND", Carrier: "ACME Freight", WindowStart: b.start, WindowEnd: b.start.Add(2 * time.Hour), ASNNumbers: []string{b.asn},
		})
		must(err)
	}
	return pool, at8.Add(-2 * time.Hour)
}

// together runs other first (it takes its row), then first, and fails on
// any error either answers.
func together(t *testing.T, first, other func() error) {
	t.Helper()
	var wg sync.WaitGroup
	errs := make([]error, 2)
	wg.Go(func() { errs[1] = other() })
	time.Sleep(200 * time.Millisecond)
	wg.Go(func() { errs[0] = first() })
	wg.Wait()
	for i, err := range errs {
		if err != nil {
			t.Errorf("transaction %d = %v, want both to commit on the first attempt", i, err)
		}
	}
}

func view(t *testing.T, svc *usecases.Service, n int) string {
	t.Helper()
	v, err := svc.GetAppointment(context.Background(), apptID(n))
	if err != nil {
		t.Fatal(err)
	}
	return v.State + " " + v.DoorCode + " " + v.CancellationReason
}

func TestARescheduleOnTheRetiringDoorAndTheRetirementBothCommitFirstTime(t *testing.T) {
	at8 := time.Date(2030, 1, 7, 8, 0, 0, 0, time.UTC)
	pool, now := lockOrderSite(t, []string{"D1", "D2"}, []booking{{"D1", "ASN-1", at8}, {"D1", "ASN-2", at8.Add(2 * time.Hour)}})
	m := newMeet()
	ret := lockOrderSvc(pool, &pauseBeforeRow{AppointmentRepo: postgres.NewAppointmentRepo(pool), m: m, id: apptID(1)}, now)
	wr := lockOrderSvc(pool, &pauseAroundDoor{AppointmentRepo: postgres.NewAppointmentRepo(pool), side: m.b, door: "D1"}, now)
	ctx := context.Background()
	together(t,
		func() error { return ret.ConsumeSlotDecommissioned(ctx, "evt-retire-1", "D1") },
		func() error { // holds row 1, then wants door D1, which the retirement holds
			_, err := wr.RescheduleAppointment(ctx, usecases.RescheduleCommand{AppointmentID: apptID(1), DoorCode: "D1",
				WindowStart: at8.Add(6 * time.Hour), WindowEnd: at8.Add(8 * time.Hour)})
			if !errors.Is(err, dockappointment.ErrUnknownDoor) {
				return errors.Join(errors.New("the reschedule must find D1 retired"), err)
			}
			return nil
		})
	if got := view(t, ret, 1); got != "BOOKED D1 " {
		t.Fatalf("appointment 1 = %q, want it left on D1 for the pass (its row was busy)", got)
	}
	if got := view(t, ret, 2); got != "BOOKED D2 " {
		t.Fatalf("appointment 2 = %q, want it moved to D2", got)
	}
	if _, err := ret.RunRetiredDoorPass(ctx); err != nil {
		t.Fatal(err)
	}
	if got := view(t, ret, 1); got != "BOOKED D2 " {
		t.Fatalf("appointment 1 after the pass = %q, want it moved to D2", got)
	}
}

func TestADockFactAtTheTargetDoorAndTheRetirementBothCommitFirstTime(t *testing.T) {
	at8 := time.Date(2030, 1, 7, 8, 0, 0, 0, time.UTC)
	pool, now := lockOrderSite(t, []string{"D1", "D2"}, []booking{{"D1", "ASN-1", at8}, {"D1", "ASN-2", at8.Add(2 * time.Hour)}})
	m := newMeet()
	// the retirement moves appointment 1 onto D2 (holds D2), then reaches row 2;
	// the dock fact holds row 2 and wants D2.
	ret := lockOrderSvc(pool, &pauseBeforeRow{AppointmentRepo: postgres.NewAppointmentRepo(pool), m: m, id: apptID(2)}, now)
	wr := lockOrderSvc(pool, &pauseAroundDoor{AppointmentRepo: postgres.NewAppointmentRepo(pool), side: m.b, door: "D2"}, now)
	ctx := context.Background()
	together(t,
		func() error { return ret.ConsumeSlotDecommissioned(ctx, "evt-retire-1", "D1") },
		func() error { return wr.ConsumeTrailerDocked(ctx, "evt-dock-2", "WH1", apptID(2), "D2", now) })
	if got := view(t, ret, 1); got != "BOOKED D2 " {
		t.Fatalf("appointment 1 = %q, want it moved to D2", got)
	}
	if got := view(t, ret, 2); got != "BOOKED D2 " {
		t.Fatalf("appointment 2 = %q, want it at D2 where its trailer docked", got)
	}
}

func TestTheRetiredDoorPassAndARetirementOfItsCandidateDoorBothCommitFirstTime(t *testing.T) {
	at8 := time.Date(2030, 1, 7, 8, 0, 0, 0, time.UTC)
	// appointment 1 on D1 (gone from the copy below), 2 keeps D2 busy at 08-10,
	// 3 is on D3 at 10-12.
	pool, now := lockOrderSite(t, []string{"D1", "D2", "D3"}, []booking{{"D1", "ASN-1", at8}, {"D2", "ASN-2", at8}, {"D3", "ASN-3", at8.Add(2 * time.Hour)}})
	ctx := context.Background()
	if err := postgres.NewDoorStore(pool).RemoveDoor(ctx, "D1"); err != nil {
		t.Fatal(err)
	}
	m := newMeet()
	// the pass tries D2 (refused) then wants D3; the retirement of D3 moves
	// appointment 3 and wants D2. Each pauses once it holds its first door.
	pass := lockOrderSvc(pool, &pauseAroundDoor{AppointmentRepo: postgres.NewAppointmentRepo(pool), side: m.a, door: "D2", after: true}, now)
	ret := lockOrderSvc(pool, &pauseAroundDoor{AppointmentRepo: postgres.NewAppointmentRepo(pool), side: m.b, door: "D3", after: true}, now)
	together(t,
		func() error { return ret.ConsumeSlotDecommissioned(ctx, "evt-retire-3", "D3") },
		func() error {
			res, err := pass.RunRetiredDoorPass(ctx)
			if err == nil && res.Count != 1 {
				return errors.New("the pass must handle appointment 1")
			}
			return err
		})
	if got := view(t, ret, 3); got != "BOOKED D2 " {
		t.Fatalf("appointment 3 = %q, want it moved to D2", got)
	}
}

func TestTryLockAnswersFalseForARowAnotherTransactionHolds(t *testing.T) {
	at8 := time.Date(2030, 1, 7, 8, 0, 0, 0, time.UTC)
	pool, _ := lockOrderSite(t, []string{"D1"}, []booking{{"D1", "ASN-1", at8}})
	repo, uow := postgres.NewAppointmentRepo(pool), postgres.NewUnitOfWork(pool)
	ctx := context.Background()
	held, release := make(chan struct{}), make(chan struct{})
	var wg sync.WaitGroup
	wg.Go(func() {
		_ = uow.Do(ctx, func(ctx context.Context) error {
			if _, err := repo.GetForUpdate(ctx, apptID(1)); err != nil {
				return err
			}
			close(held)
			<-release
			return nil
		})
	})
	<-held
	err := uow.Do(ctx, func(ctx context.Context) error {
		free, err := repo.TryLock(ctx, apptID(1))
		if err == nil && free {
			err = errors.New("TryLock acquired a row another transaction holds")
		}
		return err
	})
	close(release)
	wg.Wait()
	if err != nil {
		t.Fatal(err)
	}
	if free, err := repo.TryLock(ctx, apptID(9)); err != nil || free {
		t.Fatalf("TryLock of an unknown appointment = %v, %v", free, err)
	}
}
