// Package dockplan holds the reschedule plan of the dock calendar: the pure,
// deterministic logic that turns the appointments an event left without a
// usable door window into ONE proposal (the earliest valid slot per
// appointment, plus the ones that cannot be placed and why), and the Plan
// aggregate that stores the proposal until a person approves it (ADR 0016).
// It decides nothing about the calendar itself: the free windows come from
// dockcalendar.Availability, the booking rules stay with dockappointment, and
// no clock is read here. Pure Go, no I/O.
package dockplan

import (
	"errors"
	"regexp"
	"time"
)

var (
	// ErrInvalidPlanID is returned when a plan id is not `plan-<uuid>`.
	ErrInvalidPlanID = errors.New("plan id must be plan-<uuid>")
	// ErrPlanNotFound is the typed miss of the plan repository: ids are minted by this service and a plan is never deleted.
	ErrPlanNotFound = errors.New("reschedule plan not found")
	// ErrPlanExpired is returned when a plan is applied at or after its expiry.
	ErrPlanExpired = errors.New("reschedule plan has expired")
	// ErrPlanAlreadyApplied is returned when a plan is applied a second time.
	ErrPlanAlreadyApplied = errors.New("reschedule plan was already applied")
	// ErrInvalidPlan is returned when a plan, a trigger or a row breaks an invariant.
	ErrInvalidPlan = errors.New("reschedule plan is inconsistent")
	// ErrInvalidRowTransition is returned when a row is resolved twice or out of position.
	ErrInvalidRowTransition = errors.New("plan row cannot take this transition")
)

var idPattern = regexp.MustCompile(`^plan-[0-9a-f]{8}-[0-9a-f]{4}-[0-9a-f]{4}-[0-9a-f]{4}-[0-9a-f]{12}$`)

// Kind says what the plan answers.
type Kind string

// The two kinds of plan.
const (
	// CapacityDrop: a door (window) lost its capacity and the appointments on it need another slot.
	CapacityDrop Kind = "CAPACITY_DROP"
	// LateArrival: BOOKED appointments past their window start under the site's late-arrival policy.
	LateArrival Kind = "LATE_ARRIVAL"
)

func (k Kind) valid() bool { return k == CapacityDrop || k == LateArrival }

// Status is the lifecycle of a plan: PROPOSED until applied once. A plan that
// is PROPOSED past its expiry is EXPIRED to every reader (EffectiveStatus).
type Status string

// The plan statuses.
const (
	Proposed Status = "PROPOSED"
	Applied  Status = "APPLIED"
	// Expired is never stored: it is what a PROPOSED plan past its expiry reads as.
	Expired Status = "EXPIRED"
)

// Action is what a plan row proposes for its appointment.
type Action string

// The row actions.
const (
	// Reschedule moves the appointment to the row's target door and window.
	Reschedule Action = "RESCHEDULE"
	// Unplaced proposes nothing: the appointment could not be placed (Reason says why).
	Unplaced Action = "UNPLACED"
	// MarkNoShow proposes to mark the appointment NO_SHOW, which frees its capacity (late-arrival policy only).
	MarkNoShow Action = "MARK_NO_SHOW"
)

func (a Action) valid() bool { return a == Reschedule || a == Unplaced || a == MarkNoShow }

// RowStatus is where one row stands.
type RowStatus string

// The row statuses.
const (
	// RowPending waits for the apply.
	RowPending RowStatus = "PENDING"
	// RowApplied: the change was made.
	RowApplied RowStatus = "APPLIED"
	// RowFailed: the change was refused by the use case; the outcome says why.
	RowFailed RowStatus = "FAILED"
	// RowSkipped: the appointment changed since the proposal, nothing was done.
	RowSkipped RowStatus = "SKIPPED"
	// RowNotPlanned: an UNPLACED row, which proposes no change.
	RowNotPlanned RowStatus = "NOT_PLANNED"
)

// Reason says why an appointment could not be placed.
type Reason string

// The closed set of unplaced reasons.
const (
	// NoDoorForDirection: no door of the site takes the appointment's direction.
	NoDoorForDirection Reason = "NO_DOOR_FOR_DIRECTION"
	// NoSlotInHorizon: no free window of the right length inside the search horizon.
	NoSlotInHorizon Reason = "NO_SLOT_IN_HORIZON"
	// CarrierSuspended: the carrier is suspended in the registry, so the move would be refused.
	CarrierSuspended Reason = "CARRIER_SUSPENDED"
	// NotRescheduleable: only a BOOKED appointment can move (this one is checked in).
	NotRescheduleable Reason = "NOT_RESCHEDULABLE"
)

func (r Reason) valid() bool {
	switch r {
	case NoDoorForDirection, NoSlotInHorizon, CarrierSuspended, NotRescheduleable:
		return true
	}
	return false
}

// timeOK reports whether t is usable as a stored instant (set).
func timeOK(t time.Time) bool { return !t.IsZero() }
