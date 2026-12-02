package postgres

import (
	"context"
	"errors"
	"fmt"
	"time"

	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgxpool"

	"github.com/claudioed/dock-scheduling/internal/domain/dockappointment"
	"github.com/claudioed/dock-scheduling/internal/domain/dockplan"
	"github.com/claudioed/dock-scheduling/internal/domain/shared"
)

// PlanRepo is the pgx-backed ports.PlanRepo over reschedule_plans and
// reschedule_plan_rows (ADR 0016). Inside a UnitOfWork every statement joins
// the carried transaction.
type PlanRepo struct {
	pool *pgxpool.Pool
}

// NewPlanRepo constructs a PlanRepo over pool.
func NewPlanRepo(pool *pgxpool.Pool) *PlanRepo { return &PlanRepo{pool: pool} }

func nullTime(t time.Time) *time.Time {
	if t.IsZero() {
		return nil
	}
	u := t.UTC()
	return &u
}

func zeroTime(t *time.Time) time.Time {
	if t == nil {
		return time.Time{}
	}
	return t.UTC()
}

// Insert implements ports.PlanRepo.
func (r *PlanRepo) Insert(ctx context.Context, p *dockplan.Plan) error {
	s := p.Snapshot()
	q := queryFor(ctx, r.pool)
	_, err := q.Exec(ctx, `
		INSERT INTO reschedule_plans (plan_id, site_id, kind, status, trigger_door, trigger_from, trigger_to, trigger_closure, created_at, expires_at, applied_at, version)
		VALUES ($1,$2,$3,$4,$5,$6,$7,$8,$9,$10,$11,$12)`,
		s.ID, s.SiteID, string(s.Kind), string(s.Status), string(s.Trigger.Door), nullTime(s.Trigger.From), nullTime(s.Trigger.To), s.Trigger.ClosureID,
		s.CreatedAt, s.ExpiresAt, nullTime(s.AppliedAt), s.Version)
	if err != nil {
		return fmt.Errorf("insert reschedule plan %s: %w", s.ID, err)
	}
	for _, row := range s.Rows {
		_, err := q.Exec(ctx, `
			INSERT INTO reschedule_plan_rows (plan_id, position, appointment_id, expected_version, action, from_door, from_start, from_end, to_door, to_start, to_end, reason, status, outcome)
			VALUES ($1,$2,$3,$4,$5,$6,$7,$8,$9,$10,$11,$12,$13,$14)`,
			s.ID, row.Position, row.AppointmentID, row.ExpectedVersion, string(row.Action), string(row.FromDoor), row.FromStart.UTC(), row.FromEnd.UTC(),
			string(row.ToDoor), nullTime(row.ToStart), nullTime(row.ToEnd), string(row.Reason), string(row.Status), row.Outcome)
		if err != nil {
			return fmt.Errorf("insert row %d of reschedule plan %s: %w", row.Position, s.ID, err)
		}
	}
	return nil
}

// Get implements ports.PlanRepo.
func (r *PlanRepo) Get(ctx context.Context, id string) (*dockplan.Plan, error) {
	return r.load(ctx, id, "")
}

// GetForUpdate implements ports.PlanRepo.
func (r *PlanRepo) GetForUpdate(ctx context.Context, id string) (*dockplan.Plan, error) {
	return r.load(ctx, id, " FOR UPDATE")
}

func (r *PlanRepo) load(ctx context.Context, id, lock string) (*dockplan.Plan, error) {
	q := queryFor(ctx, r.pool)
	var s dockplan.Snapshot
	var kind, status, door string
	var from, to, applied *time.Time
	err := q.QueryRow(ctx, `
		SELECT plan_id, site_id, kind, status, trigger_door, trigger_from, trigger_to, trigger_closure, created_at, expires_at, applied_at, version
		FROM reschedule_plans WHERE plan_id = $1`+lock, id).
		Scan(&s.ID, &s.SiteID, &kind, &status, &door, &from, &to, &s.Trigger.ClosureID, &s.CreatedAt, &s.ExpiresAt, &applied, &s.Version)
	if errors.Is(err, pgx.ErrNoRows) {
		return nil, dockplan.ErrPlanNotFound
	}
	if err != nil {
		return nil, fmt.Errorf("read reschedule plan %s: %w", id, err)
	}
	s.Kind, s.Status, s.Trigger.Door = dockplan.Kind(kind), dockplan.Status(status), shared.DoorCode(door)
	s.Trigger.From, s.Trigger.To, s.AppliedAt = zeroTime(from), zeroTime(to), zeroTime(applied)
	if s.Rows, err = r.rows(ctx, id); err != nil {
		return nil, err
	}
	return dockplan.Restore(s)
}

func (r *PlanRepo) rows(ctx context.Context, id string) ([]dockplan.Row, error) {
	rows, err := queryFor(ctx, r.pool).Query(ctx, `
		SELECT position, appointment_id, expected_version, action, from_door, from_start, from_end, to_door, to_start, to_end, reason, status, outcome
		FROM reschedule_plan_rows WHERE plan_id = $1 ORDER BY position`, id)
	if err != nil {
		return nil, fmt.Errorf("read the rows of reschedule plan %s: %w", id, err)
	}
	defer rows.Close()
	var out []dockplan.Row
	for rows.Next() {
		var row dockplan.Row
		var action, fromDoor, toDoor, reason, status string
		var toStart, toEnd *time.Time
		if err := rows.Scan(&row.Position, &row.AppointmentID, &row.ExpectedVersion, &action, &fromDoor, &row.FromStart, &row.FromEnd, &toDoor, &toStart, &toEnd, &reason, &status, &row.Outcome); err != nil {
			return nil, fmt.Errorf("scan a row of reschedule plan %s: %w", id, err)
		}
		row.Action, row.FromDoor, row.ToDoor, row.Reason, row.Status = dockplan.Action(action), shared.DoorCode(fromDoor), shared.DoorCode(toDoor), dockplan.Reason(reason), dockplan.RowStatus(status)
		row.FromStart, row.FromEnd, row.ToStart, row.ToEnd = row.FromStart.UTC(), row.FromEnd.UTC(), zeroTime(toStart), zeroTime(toEnd)
		out = append(out, row)
	}
	if err := rows.Err(); err != nil {
		return nil, fmt.Errorf("read the rows of reschedule plan %s: %w", id, err)
	}
	return out, nil
}

// Update implements ports.PlanRepo: the status, the application time, the
// version and the row outcomes; the proposal itself never changes.
func (r *PlanRepo) Update(ctx context.Context, p *dockplan.Plan, expectedVersion int64) error {
	s := p.Snapshot()
	q := queryFor(ctx, r.pool)
	tag, err := q.Exec(ctx, `UPDATE reschedule_plans SET status = $2, applied_at = $3, version = $4 WHERE plan_id = $1 AND version = $5`,
		s.ID, string(s.Status), nullTime(s.AppliedAt), s.Version, expectedVersion)
	if err != nil {
		return fmt.Errorf("update reschedule plan %s: %w", s.ID, err)
	}
	if tag.RowsAffected() != 1 {
		return dockappointment.ErrConcurrentUpdate
	}
	for _, row := range s.Rows {
		if _, err := q.Exec(ctx, `UPDATE reschedule_plan_rows SET status = $3, outcome = $4 WHERE plan_id = $1 AND position = $2`,
			s.ID, row.Position, string(row.Status), row.Outcome); err != nil {
			return fmt.Errorf("update row %d of reschedule plan %s: %w", row.Position, s.ID, err)
		}
	}
	return nil
}
