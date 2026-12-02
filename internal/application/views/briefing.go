package views

import "time"

// BriefingCountsView are the exact totals of a dock briefing; the lists below
// them are cut at BriefingListCap rows each.
type BriefingCountsView struct {
	Appointments      int
	OverbookedHours   int
	MissingReferences int
	AtRisk            int
	SuspendedCarriers int
}

// OverbookedHourView is one hour with more appointments than open doors.
type OverbookedHourView struct {
	From         time.Time
	To           time.Time
	Appointments int
	OpenDoors    int
}

// MissingReferenceView is a BOOKED appointment whose references fail the
// booking rule today (an ASN that is unknown or cancelled, an outbound visit
// with neither a shipment reference nor a known cpt id).
type MissingReferenceView struct {
	AppointmentID string
	DoorCode      string
	Direction     string
	CarrierSCAC   string
	WindowStart   time.Time
	WindowEnd     time.Time
	Reason        string
	Detail        []string
}

// BriefingAppointmentView is an appointment as the briefing lists it.
type BriefingAppointmentView struct {
	AppointmentID string
	DoorCode      string
	Direction     string
	CarrierSCAC   string
	WindowStart   time.Time
	WindowEnd     time.Time
	AtRiskCause   string
	EtaAt         *time.Time
}

// SuspendedCarrierView is a suspended carrier that still holds BOOKED
// appointments in the day.
type SuspendedCarrierView struct {
	SCAC             string
	Name             string
	SuspensionReason string
	SuspendedAt      *time.Time
	Appointments     []BriefingAppointmentView
}

// BriefingView is the pre-shift dock briefing of one site and day.
type BriefingView struct {
	SiteID            string
	From              time.Time
	To                time.Time
	GeneratedAt       time.Time
	Counts            BriefingCountsView
	Truncated         bool
	OverbookedHours   []OverbookedHourView
	MissingReferences []MissingReferenceView
	AtRisk            []BriefingAppointmentView
	SuspendedCarriers []SuspendedCarrierView
}
