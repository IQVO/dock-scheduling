package dockplan

import (
	"fmt"
	"time"

	"github.com/claudioed/dock-scheduling/internal/domain/shared"
)

// Trigger records what the plan was proposed for: the door and the time
// window that lost capacity (CAPACITY_DROP), with the closure id when the
// plan was proposed from a closure. A LATE_ARRIVAL plan has none (the zero value).
type Trigger struct {
	Door      shared.DoorCode
	From      time.Time
	To        time.Time
	ClosureID string
}

// Row is one appointment of a plan. A RESCHEDULE row carries the target door
// and window, an UNPLACED row the Reason. The
// ExpectedVersion is the version the proposal was made against: the apply
// skips the row when the appointment is at another version.
type Row struct {
	Position        int
	AppointmentID   string
	ExpectedVersion int64
	Action          Action
	FromDoor        shared.DoorCode
	FromStart       time.Time
	FromEnd         time.Time
	ToDoor          shared.DoorCode
	ToStart         time.Time
	ToEnd           time.Time
	Reason          Reason
	Status          RowStatus
	Outcome         string
}

// Plan is the aggregate: ONE stored proposal for one site, applied at most
// once and never after its expiry (ADR 0016).
type Plan struct {
	id        string
	site      shared.SiteID
	kind      Kind
	trigger   Trigger
	status    Status
	createdAt time.Time
	expiresAt time.Time
	appliedAt time.Time
	rows      []Row
	version   int64
}

// Snapshot is the persisted form of a plan.
type Snapshot struct {
	ID        string
	SiteID    string
	Kind      Kind
	Trigger   Trigger
	Status    Status
	CreatedAt time.Time
	ExpiresAt time.Time
	AppliedAt time.Time
	Rows      []Row
	Version   int64
}

// CheckID returns ErrInvalidPlanID unless id is `plan-<uuid>`.
func CheckID(id string) error {
	if !idPattern.MatchString(id) {
		return ErrInvalidPlanID
	}
	return nil
}

// New proposes a plan: PROPOSED, version 1, every actionable row PENDING and
// every UNPLACED row NOT_PLANNED, expiring ttl after now. rows must be
// numbered 1..n in order; the planner's order is the apply order.
func New(id, site string, kind Kind, trigger Trigger, rows []Row, now time.Time, ttl time.Duration) (*Plan, error) {
	if err := CheckID(id); err != nil {
		return nil, err
	}
	siteID, err := shared.NewSiteID(site)
	if err != nil {
		return nil, err
	}
	if !kind.valid() || ttl <= 0 || !timeOK(now) || len(rows) == 0 {
		return nil, ErrInvalidPlan
	}
	p := &Plan{id: id, site: siteID, kind: kind, trigger: trigger, status: Proposed, createdAt: now.UTC(), expiresAt: now.Add(ttl).UTC(), version: 1}
	for i, r := range rows {
		if r.Position != i+1 {
			return nil, fmt.Errorf("%w: rows are numbered 1..n in order, got position %d", ErrInvalidPlan, r.Position)
		}
		r.Status = RowPending
		if r.Action == Unplaced {
			r.Status = RowNotPlanned
		}
		if err := checkRow(r); err != nil {
			return nil, err
		}
		p.rows = append(p.rows, r)
	}
	return p, nil
}

// checkRow holds the shape of a row: a RESCHEDULE row has a target, an
// UNPLACED row a known reason and no target, a MARK_NO_SHOW row neither.
func checkRow(r Row) error {
	bad := func(why string) error { return fmt.Errorf("%w: row %d %s", ErrInvalidPlan, r.Position, why) }
	if !r.Action.valid() || r.AppointmentID == "" || r.ExpectedVersion < 1 {
		return bad("has no action, appointment or version")
	}
	if r.FromDoor == "" || !timeOK(r.FromStart) || !r.FromEnd.After(r.FromStart) {
		return bad("has no door or window to move from")
	}
	switch r.Action {
	case Unplaced:
		return checkUnplaced(r, bad)
	case MarkNoShow:
		return checkNoShow(r, bad)
	}
	if r.ToDoor == "" || !timeOK(r.ToStart) || !r.ToEnd.After(r.ToStart) || r.Reason != "" {
		return bad("needs a target door and window and no reason")
	}
	return nil
}

// checkNoShow: a MARK_NO_SHOW row proposes neither a target nor a reason.
func checkNoShow(r Row, bad func(string) error) error {
	if r.ToDoor != "" || timeOK(r.ToStart) || timeOK(r.ToEnd) || r.Reason != "" {
		return bad("proposes no target and no reason")
	}
	return nil
}

// checkUnplaced: an UNPLACED row has a known reason and no target.
func checkUnplaced(r Row, bad func(string) error) error {
	if r.ToDoor != "" || timeOK(r.ToStart) || timeOK(r.ToEnd) || !r.Reason.valid() {
		return bad("needs a known reason and no target")
	}
	return nil
}

// ID returns the plan id.
func (p *Plan) ID() string { return p.id }

// SiteID returns the site.
func (p *Plan) SiteID() shared.SiteID { return p.site }

// Kind returns the kind of plan.
func (p *Plan) Kind() Kind { return p.kind }

// Trigger returns what the plan was proposed for.
func (p *Plan) Trigger() Trigger { return p.trigger }

// Status returns the stored status (PROPOSED or APPLIED).
func (p *Plan) Status() Status { return p.status }

// CreatedAt returns when the plan was proposed.
func (p *Plan) CreatedAt() time.Time { return p.createdAt }

// ExpiresAt returns the instant from which the plan can no longer be applied.
func (p *Plan) ExpiresAt() time.Time { return p.expiresAt }

// AppliedAt returns when the plan was applied, or the zero time.
func (p *Plan) AppliedAt() time.Time { return p.appliedAt }

// Version returns the optimistic-lock version (1 at proposal, +1 per applied plan).
func (p *Plan) Version() int64 { return p.version }

// Rows returns a copy of the rows in apply order.
func (p *Plan) Rows() []Row { return append([]Row(nil), p.rows...) }

// EffectiveStatus is what a reader sees: a PROPOSED plan at or past its expiry reads EXPIRED.
func (p *Plan) EffectiveStatus(now time.Time) Status {
	if p.status == Proposed && !now.Before(p.expiresAt) {
		return Expired
	}
	return p.status
}

// CheckApplicable returns ErrPlanAlreadyApplied for an applied plan and
// ErrPlanExpired at or after the expiry; the already-applied check comes first.
func (p *Plan) CheckApplicable(now time.Time) error {
	if p.status == Applied {
		return ErrPlanAlreadyApplied
	}
	if !now.Before(p.expiresAt) {
		return ErrPlanExpired
	}
	return nil
}

// Resolve records the outcome of one PENDING row (APPLIED, FAILED or SKIPPED).
func (p *Plan) Resolve(position int, status RowStatus, outcome string) error {
	if position < 1 || position > len(p.rows) {
		return fmt.Errorf("%w: no row %d", ErrInvalidRowTransition, position)
	}
	r := &p.rows[position-1]
	if r.Status != RowPending || (status != RowApplied && status != RowFailed && status != RowSkipped) {
		return fmt.Errorf("%w: row %d is %s, cannot become %s", ErrInvalidRowTransition, position, r.Status, status)
	}
	r.Status, r.Outcome = status, outcome
	return nil
}

// Complete closes an applied plan: every actionable row must be resolved.
func (p *Plan) Complete(now time.Time) error {
	if err := p.CheckApplicable(now); err != nil {
		return err
	}
	for _, r := range p.rows {
		if r.Status == RowPending {
			return fmt.Errorf("%w: row %d is still pending", ErrInvalidRowTransition, r.Position)
		}
	}
	p.status, p.appliedAt = Applied, now.UTC()
	p.version++
	return nil
}

// Snapshot returns the persisted form.
func (p *Plan) Snapshot() Snapshot {
	return Snapshot{
		ID: p.id, SiteID: string(p.site), Kind: p.kind, Trigger: p.trigger, Status: p.status,
		CreatedAt: p.createdAt, ExpiresAt: p.expiresAt, AppliedAt: p.appliedAt, Rows: p.Rows(), Version: p.version,
	}
}

// Restore rebuilds a persisted plan, re-validating its invariants.
func Restore(s Snapshot) (*Plan, error) {
	if err := CheckID(s.ID); err != nil {
		return nil, err
	}
	site, err := shared.NewSiteID(s.SiteID)
	if err != nil {
		return nil, err
	}
	applied := s.Status == Applied
	if !s.Kind.valid() || (s.Status != Proposed && !applied) || s.Version < 1 || !s.ExpiresAt.After(s.CreatedAt) || len(s.Rows) == 0 ||
		applied != timeOK(s.AppliedAt) {
		return nil, ErrInvalidPlan
	}
	p := &Plan{id: s.ID, site: site, kind: s.Kind, trigger: s.Trigger, status: s.Status, createdAt: s.CreatedAt.UTC(), expiresAt: s.ExpiresAt.UTC(), version: s.Version}
	if applied {
		p.appliedAt = s.AppliedAt.UTC()
	}
	if p.rows, err = restoreRows(s.Rows, applied); err != nil {
		return nil, err
	}
	return p, nil
}

// restoreRows validates the stored rows: numbered 1..n, shaped for their
// action, with a status that fits it, and none PENDING in an applied plan.
func restoreRows(in []Row, applied bool) ([]Row, error) {
	out := make([]Row, 0, len(in))
	for i, r := range in {
		if r.Position != i+1 || !validRowStatus(r) {
			return nil, fmt.Errorf("%w: row %d", ErrInvalidPlan, r.Position)
		}
		if err := checkRow(r); err != nil {
			return nil, err
		}
		if applied && r.Status == RowPending {
			return nil, fmt.Errorf("%w: row %d is pending in an applied plan", ErrInvalidPlan, r.Position)
		}
		out = append(out, r)
	}
	return out, nil
}

// validRowStatus holds the status of a stored row to its action and the plan
// state: an UNPLACED row is NOT_PLANNED and no other row is; a PENDING row
// does not survive an applied plan (the caller checks the plan state).
func validRowStatus(r Row) bool {
	if r.Action == Unplaced {
		return r.Status == RowNotPlanned
	}
	switch r.Status {
	case RowPending, RowApplied, RowFailed, RowSkipped:
		return true
	}
	return false
}
