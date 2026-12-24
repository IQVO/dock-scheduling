package repocontract

import (
	"context"
	"errors"
	"fmt"
	"reflect"
	"testing"
	"time"

	"github.com/claudioed/dock-scheduling/internal/domain/dockappointment"
	"github.com/claudioed/dock-scheduling/internal/domain/dockplan"
	"github.com/claudioed/dock-scheduling/internal/domain/shared"
)

const contractPlanID = "plan-123e4567-e89b-12d3-a456-426614174000"

func contractPlan(t *testing.T) *dockplan.Plan {
	t.Helper()
	moved := dockplan.Row{
		Position: 1, AppointmentID: "appt-1", ExpectedVersion: 2, Action: dockplan.Reschedule, FromDoor: "D1", FromStart: base, FromEnd: base.Add(time.Hour),
		ToDoor: "D2", ToStart: base.Add(2 * time.Hour), ToEnd: base.Add(3 * time.Hour),
	}
	stuck := dockplan.Row{Position: 2, AppointmentID: "appt-2", ExpectedVersion: 1, Action: dockplan.Unplaced, FromDoor: "D1", FromStart: base, FromEnd: base.Add(time.Hour), Reason: dockplan.NoSlotInHorizon}
	trig := dockplan.Trigger{Door: "D1", From: base, To: base.Add(4 * time.Hour), ClosureID: "clo-123e4567-e89b-12d3-a456-426614174001"}
	p, err := dockplan.New(contractPlanID, "WH1", dockplan.CapacityDrop, trig, []dockplan.Row{moved, stuck}, base, time.Hour)
	if err != nil {
		t.Fatal(err)
	}
	return p
}

func runPlans(t *testing.T, f Factory) {
	ctx := context.Background()
	e := f(t)
	if _, err := e.Plans.Get(ctx, contractPlanID); !errors.Is(err, dockplan.ErrPlanNotFound) {
		t.Fatalf("a missing plan: %v", err)
	}
	if _, err := e.Plans.GetForUpdate(ctx, contractPlanID); !errors.Is(err, dockplan.ErrPlanNotFound) {
		t.Fatalf("a missing plan under lock: %v", err)
	}
	p := contractPlan(t)
	if err := e.Plans.Insert(ctx, p); err != nil {
		t.Fatal(err)
	}
	if err := e.Plans.Insert(ctx, p); err == nil {
		t.Fatal("a second insert of one plan id must fail")
	}
	got, err := e.Plans.Get(ctx, contractPlanID)
	if err != nil {
		t.Fatal(err)
	}
	if !samePlan(got.Snapshot(), p.Snapshot()) {
		t.Fatalf("stored plan differs:\n%+v\n%+v", got.Snapshot(), p.Snapshot())
	}
	runPlanUpdate(t, e, got)
}

// An applied plan is stored with its rows and version, and only once.
func runPlanUpdate(t *testing.T, e Env, got *dockplan.Plan) {
	ctx := context.Background()
	if err := got.Resolve(1, dockplan.RowApplied, "moved"); err != nil {
		t.Fatal(err)
	}
	if err := got.Complete(base.Add(10 * time.Minute)); err != nil {
		t.Fatal(err)
	}
	if err := e.Plans.Update(ctx, got, 7); !errors.Is(err, dockappointment.ErrConcurrentUpdate) {
		t.Fatalf("update with a stale version: %v", err)
	}
	if err := e.Plans.Update(ctx, got, 1); err != nil {
		t.Fatal(err)
	}
	done, err := e.Plans.GetForUpdate(ctx, contractPlanID)
	if err != nil {
		t.Fatal(err)
	}
	s := done.Snapshot()
	r0, r1 := s.Rows[0], s.Rows[1]
	if got := fmt.Sprintf("%s v%d %v %s/%s %s/%s", s.Status, s.Version, s.AppliedAt.Equal(base.Add(10*time.Minute)), r0.Status, r0.Outcome, r1.Status, r1.Outcome); got != "APPLIED v2 true APPLIED/moved NOT_PLANNED/" {
		t.Fatalf("applied plan = %s", got)
	}
	if err := e.Plans.Update(ctx, done, 1); !errors.Is(err, dockappointment.ErrConcurrentUpdate) {
		t.Fatalf("the second update of the applied plan: %v", err)
	}
}

// samePlan compares two snapshots with every instant in UTC, so a driver's
// zone does not matter.
func samePlan(a, b dockplan.Snapshot) bool { return reflect.DeepEqual(utcPlan(a), utcPlan(b)) }

func utcPlan(s dockplan.Snapshot) dockplan.Snapshot {
	s.CreatedAt, s.ExpiresAt, s.AppliedAt = s.CreatedAt.UTC(), s.ExpiresAt.UTC(), s.AppliedAt.UTC()
	s.Trigger.From, s.Trigger.To = s.Trigger.From.UTC(), s.Trigger.To.UTC()
	rows := make([]dockplan.Row, len(s.Rows))
	for i, r := range s.Rows {
		r.FromStart, r.FromEnd, r.ToStart, r.ToEnd = r.FromStart.UTC(), r.FromEnd.UTC(), r.ToStart.UTC(), r.ToEnd.UTC()
		rows[i] = r
	}
	s.Rows = rows
	return s
}

// A plan inserted in a unit of work that fails is gone with it.
func runPlanRollback(t *testing.T, f Factory) {
	ctx := context.Background()
	e := f(t)
	boom := errors.New("boom")
	err := e.UoW.Do(ctx, func(ctx context.Context) error {
		if err := e.Plans.Insert(ctx, contractPlan(t)); err != nil {
			return err
		}
		return boom
	})
	if !errors.Is(err, boom) {
		t.Fatalf("Do = %v", err)
	}
	if _, err := e.Plans.Get(ctx, contractPlanID); !errors.Is(err, dockplan.ErrPlanNotFound) {
		t.Fatalf("a rolled-back plan must not exist: %v", err)
	}
}

// SiteDoors lists the doors of one site by door code and nothing of another site.
func runSiteDoors(t *testing.T, f Factory) {
	ctx := context.Background()
	e := f(t)
	if got, err := e.Doors.SiteDoors(ctx, "WH1"); err != nil || len(got) != 0 {
		t.Fatalf("a site with no door: %v, %v", got, err)
	}
	for _, step := range []error{
		e.Doors.UpsertZone(ctx, "zone-1", "WH1"), e.Doors.UpsertZone(ctx, "zone-2", "WH2"),
		e.Doors.UpsertDoor(ctx, "WH1-D2", "zone-1", shared.FlowOutbound, ""), e.Doors.UpsertDoor(ctx, "WH1-D1", "zone-1", shared.FlowBoth, "4006381333931"),
		e.Doors.UpsertDoor(ctx, "WH2-D1", "zone-2", shared.FlowInbound, ""), e.Doors.UpsertDoor(ctx, "ORPHAN", "zone-9", shared.FlowInbound, ""),
	} {
		if step != nil {
			t.Fatal(step)
		}
	}
	got, err := e.Doors.SiteDoors(ctx, "WH1")
	if err != nil || len(got) != 2 {
		t.Fatalf("doors of WH1 = %+v, %v", got, err)
	}
	line := func(d *dockappointment.Door) string { return fmt.Sprintf("%s %s %s %s", d.Code, d.Flow, d.GLN, d.Site) }
	if line(got[0]) != "WH1-D1 Both 4006381333931 WH1" || line(got[1]) != "WH1-D2 Outbound  WH1" {
		t.Fatalf("doors of WH1 = %s | %s", line(got[0]), line(got[1]))
	}
	if other, _ := e.Doors.SiteDoors(ctx, "WH2"); len(other) != 1 || other[0].Code != "WH2-D1" {
		t.Fatalf("doors of WH2 = %+v", other)
	}
	runSiteDoorsBytewise(t, e)
}

// runSiteDoorsBytewise: door codes sort bytewise, upper case before lower case
// and punctuation counted, whatever the database's default collation.
func runSiteDoorsBytewise(t *testing.T, e Env) {
	ctx := context.Background()
	for _, step := range []error{
		e.Doors.UpsertZone(ctx, "zone-3", "WH3"),
		e.Doors.UpsertDoor(ctx, "d-1", "zone-3", shared.FlowBoth, ""), e.Doors.UpsertDoor(ctx, "D2", "zone-3", shared.FlowBoth, ""),
	} {
		if step != nil {
			t.Fatal(step)
		}
	}
	got, err := e.Doors.SiteDoors(ctx, "WH3")
	if err != nil || len(got) != 2 || got[0].Code != "D2" || got[1].Code != "d-1" {
		t.Fatalf("doors of WH3 = %+v, %v: want D2 before d-1", got, err)
	}
}
