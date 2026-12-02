package dockplan

import "time"

// Verdict is what the late-arrival policy says about one BOOKED appointment
// that has not arrived.
type Verdict string

// The verdicts of Policy.Classify.
const (
	// NotLate: the policy is off, or the window has not started yet.
	NotLate Verdict = "NOT_LATE"
	// InGrace: the window started and the grace has not run out: the next valid slot is proposed.
	InGrace Verdict = "IN_GRACE"
	// Waiting: the grace ran out but the no-show instant has not come: nothing is proposed yet.
	Waiting Verdict = "WAITING"
	// NoShow: the no-show instant came: marking the appointment no-show is proposed, which frees its capacity.
	NoShow Verdict = "NO_SHOW"
)

// Policy is the late-arrival policy of a site (ADR 0016): opt-in, OFF when
// Grace is zero. Both durations count from the start of the booked window.
type Policy struct {
	// Grace is how long after its window start a late appointment can still be moved to the next valid slot.
	Grace time.Duration
	// NoShowAfter is when, after its window start, a no-show is proposed; zero means "as soon as the grace is over".
	NoShowAfter time.Duration
}

// Enabled reports whether the site opted in.
func (p Policy) Enabled() bool { return p.Grace > 0 }

// NoShowAt returns the instant from which a no-show is proposed for a window
// that starts at start.
func (p Policy) NoShowAt(start time.Time) time.Time {
	return start.Add(max(p.NoShowAfter, p.Grace))
}

// Classify says what the policy proposes for a BOOKED appointment whose
// window starts at start, at instant now. Pure: now is an argument.
func (p Policy) Classify(start, now time.Time) Verdict {
	switch {
	case !p.Enabled() || !now.After(start):
		return NotLate
	case !now.After(start.Add(p.Grace)):
		return InGrace
	case now.Before(p.NoShowAt(start)):
		return Waiting
	}
	return NoShow
}
