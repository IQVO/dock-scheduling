package memory

import (
	"context"

	"github.com/claudioed/dock-scheduling/internal/application/ports"
	"github.com/claudioed/dock-scheduling/internal/domain/dockappointment"
	"github.com/claudioed/dock-scheduling/internal/domain/dockplan"
)

// Plans returns the ports.PlanRepo view of the store.
func (s *Store) Plans() ports.PlanRepo { return plans{s} }

type plans struct{ s *Store }

func (p plans) Insert(ctx context.Context, plan *dockplan.Plan) (err error) {
	snap := plan.Snapshot()
	p.s.locked(ctx, func() {
		if _, dup := p.s.st.plans[snap.ID]; dup {
			err = dockappointment.ErrConcurrentUpdate
			return
		}
		p.s.st.plans[snap.ID] = snap
	})
	return err
}

func (p plans) Get(ctx context.Context, id string) (plan *dockplan.Plan, err error) {
	p.s.locked(ctx, func() {
		snap, ok := p.s.st.plans[id]
		if !ok {
			err = dockplan.ErrPlanNotFound
			return
		}
		snap.Rows = append(snap.Rows[:0:0], snap.Rows...)
		plan, err = dockplan.Restore(snap)
	})
	return plan, err
}

func (p plans) GetForUpdate(ctx context.Context, id string) (*dockplan.Plan, error) {
	return p.Get(ctx, id)
}

func (p plans) Update(ctx context.Context, plan *dockplan.Plan, expected int64) (err error) {
	snap := plan.Snapshot()
	p.s.locked(ctx, func() {
		cur, ok := p.s.st.plans[snap.ID]
		if !ok || cur.Version != expected {
			err = dockappointment.ErrConcurrentUpdate
			return
		}
		p.s.st.plans[snap.ID] = snap
	})
	return err
}
