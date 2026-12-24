//go:build integration

package postgres_test

import (
	"context"
	"fmt"
	"sync"
	"testing"
	"time"

	"github.com/claudioed/dock-scheduling/internal/adapters/outbound/memory"
	"github.com/claudioed/dock-scheduling/internal/adapters/outbound/postgres"
	"github.com/claudioed/dock-scheduling/internal/application/ports"
	"github.com/claudioed/dock-scheduling/internal/application/usecases"
	"github.com/claudioed/dock-scheduling/internal/domain/dockappointment"
	"github.com/claudioed/dock-scheduling/internal/domain/shared"
	"github.com/claudioed/dock-scheduling/internal/testing/pgtest"
)

// This file proves two retirements of doors of one site, each of whose
// appointments only the other door can take, both commit on the first
// attempt: the site's calendar lock orders them (ADR 0017).

type seqIDs struct {
	mu sync.Mutex
	n  int
}

func (s *seqIDs) NewAppointmentID() string {
	s.mu.Lock()
	defer s.mu.Unlock()
	s.n++
	return apptID(s.n)
}
func (s *seqIDs) NewClosureID() string { return "clo-00000000-0000-4000-8000-000000000001" }

type atClock struct{ now time.Time }

func (c atClock) Now() time.Time { return c.now }

// rendezvous holds each retirement right after it locked and removed its door
// until both got there or the wait ran out: without a site-level order both
// then hold their own door and want the other's.
type rendezvous struct {
	ports.AppointmentRepo
	mu      sync.Mutex
	armed   bool // set once the bookings are in: only the two retirements meet
	arrived int
	both    chan struct{}
}

func (r *rendezvous) ListActiveOnDoor(ctx context.Context, door shared.DoorCode) ([]*dockappointment.DockAppointment, error) {
	r.mu.Lock()
	wait := r.armed && r.arrived < 2
	if wait {
		r.arrived++
		if r.arrived == 2 {
			close(r.both)
		}
	}
	r.mu.Unlock()
	if wait {
		select {
		case <-r.both:
		case <-time.After(3 * time.Second):
		}
	}
	return r.AppointmentRepo.ListActiveOnDoor(ctx, door)
}

func TestTwoRetirementsOfOneSiteThatNeedEachOthersDoorsBothCommitFirstTime(t *testing.T) {
	pool := pgtest.NewPool(t)
	ctx := context.Background()
	at8 := time.Date(2030, 1, 7, 8, 0, 0, 0, time.UTC)
	doors := postgres.NewDoorStore(pool)
	rv := &rendezvous{AppointmentRepo: postgres.NewAppointmentRepo(pool), both: make(chan struct{})}
	svc := usecases.New(usecases.Deps{
		Appointments: rv, Calendars: postgres.NewCalendarRepo(pool), Carriers: postgres.NewCarrierRepo(pool), Doors: doors,
		Asns: postgres.NewAsnStore(pool), Cutoffs: postgres.NewCutoffStore(pool), Processed: postgres.NewProcessedEventRepo(pool),
		Events: postgres.NewOutboxPublisher(pool), Metrics: &memory.Metrics{}, IDs: &seqIDs{}, Clock: atClock{now: at8.Add(-2 * time.Hour)},
		UoW: postgres.NewUnitOfWork(pool),
	})
	for _, err := range []error{
		doors.UpsertZone(ctx, "zone-1", "WH1"),
		doors.UpsertDoor(ctx, "D1", "zone-1", shared.FlowBoth, ""), doors.UpsertDoor(ctx, "D2", "zone-1", shared.FlowBoth, ""),
		postgres.NewAsnStore(pool).Register(ctx, "ASN-1", at8), postgres.NewAsnStore(pool).Register(ctx, "ASN-2", at8),
	} {
		if err != nil {
			t.Fatal(err)
		}
	}
	// D1 is booked 08-10 and free 10-12, D2 the other way round.
	for i, b := range []struct {
		door, asn string
		start     time.Time
	}{{"D1", "ASN-1", at8}, {"D2", "ASN-2", at8.Add(2 * time.Hour)}} {
		if _, err := svc.BookAppointment(ctx, usecases.BookCommand{
			DoorCode: b.door, Direction: "INBOUND", Carrier: "ACME Freight", WindowStart: b.start, WindowEnd: b.start.Add(2 * time.Hour), ASNNumbers: []string{b.asn},
		}); err != nil {
			t.Fatalf("book %d: %v", i, err)
		}
	}

	rv.armed = true
	errs := make([]error, 2)
	var wg sync.WaitGroup
	for i, door := range []string{"D1", "D2"} {
		wg.Go(func() { errs[i] = svc.ConsumeSlotDecommissioned(ctx, fmt.Sprintf("evt-retire-%d", i), door) })
	}
	wg.Wait()
	for i, err := range errs {
		if err != nil {
			t.Fatalf("retirement %d = %v, want both to commit on the first attempt", i, err)
		}
	}
	if n := pgtest.Count(t, pool, "doors"); n != 0 {
		t.Fatalf("doors = %d, want both retired", n)
	}
	for n := 1; n <= 2; n++ {
		v, err := svc.GetAppointment(ctx, apptID(n))
		if err != nil || v.State != "CANCELLED" || v.CancellationReason != "DOOR_RETIRED" {
			t.Fatalf("appointment %d = %+v, %v: the site has no door left", n, v, err)
		}
	}
}
