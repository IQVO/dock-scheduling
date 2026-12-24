package views

import "time"

// PlanRowView is one appointment of a plan. A RESCHEDULE row has the To* fields,
// an UNPLACED row the Reason; Status and Outcome say what the apply did with it.
type PlanRowView struct {
	Position        int
	AppointmentID   string
	ExpectedVersion int64
	Action          string
	FromDoorCode    string
	FromWindowStart time.Time
	FromWindowEnd   time.Time
	ToDoorCode      string
	ToWindowStart   *time.Time
	ToWindowEnd     *time.Time
	Reason          string
	Status          string
	Outcome         string
}

// PlanTriggerView is what a plan was proposed for.
type PlanTriggerView struct {
	DoorCode  string
	From      time.Time
	To        time.Time
	ClosureID string
}

// PlanSummaryView counts the rows of a plan by what they propose and by where they stand.
type PlanSummaryView struct {
	Rows       int
	Reschedule int
	Unplaced   int
	NoShow     int
	Applied    int
	Failed     int
	Skipped    int
}

// PlanView is a stored reschedule plan, or (PlanID empty, Status NO_ACTION) the
// answer "nothing is affected", which stores nothing.
type PlanView struct {
	PlanID    string
	SiteID    string
	Kind      string
	Status    string
	Trigger   *PlanTriggerView
	CreatedAt time.Time
	ExpiresAt time.Time
	AppliedAt *time.Time
	Version   int64
	Summary   PlanSummaryView
	Rows      []PlanRowView
	Note      string
}
