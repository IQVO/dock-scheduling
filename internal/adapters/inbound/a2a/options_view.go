package a2a

import (
	"fmt"
	"time"
)

// The DTOs of the appointment_options answer: the camelCase shape of the REST
// and MCP bodies, UTC RFC 3339 times, no domain type across the boundary.

type spanView struct {
	Start time.Time `json:"start"`
	End   time.Time `json:"end"`
}

type hoursView struct {
	DoorCode *string `json:"doorCode"`
	Weekday  string  `json:"weekday"`
	OpensAt  string  `json:"opensAt"`
	ClosesAt string  `json:"closesAt"`
	Timezone string  `json:"timezone"`
}

type closureView struct {
	ClosureID string    `json:"closureId"`
	DoorCode  string    `json:"doorCode"`
	From      time.Time `json:"from"`
	To        time.Time `json:"to"`
	Reason    string    `json:"reason"`
}

// bookingRequirements are the site's rules a booking is checked against, read
// from the dock calendar (the same view as get_dock_calendar).
type bookingRequirements struct {
	SlotGranularityMinutes  int           `json:"slotGranularityMinutes"`
	MaxWindowMinutes        int           `json:"maxWindowMinutes"`
	ArrivalToleranceMinutes int           `json:"arrivalToleranceMinutes"`
	NoShowGraceMinutes      int           `json:"noShowGraceMinutes"`
	WindowRule              string        `json:"windowRule"`
	RequiredReferences      string        `json:"requiredReferences"`
	OperatingHours          []hoursView   `json:"operatingHours"`
	Closures                []closureView `json:"closures"`
}

// carrierCheck answers whether the named carrier may book: a SUSPENDED carrier
// is refused (carrier-suspended); an unregistered SCAC is accepted (ADR 0012).
type carrierCheck struct {
	SCAC             string `json:"scac"`
	Registered       bool   `json:"registered"`
	Status           string `json:"status,omitempty"`
	MayBook          bool   `json:"mayBook"`
	SuspensionReason string `json:"suspensionReason,omitempty"`
}

// doorOptions is one door's free windows inside the asked window.
type doorOptions struct {
	DoorCode    string     `json:"doorCode"`
	Found       bool       `json:"found"`
	SiteID      string     `json:"siteId,omitempty"`
	FreeWindows []spanView `json:"freeWindows"`
	Truncated   bool       `json:"truncated"`
	Detail      string     `json:"detail,omitempty"`
}

// appointmentOptions is the DTO of the appointment_options skill.
type appointmentOptions struct {
	SiteID       string              `json:"siteId"`
	Direction    string              `json:"direction"`
	WindowStart  time.Time           `json:"windowStart"`
	WindowEnd    time.Time           `json:"windowEnd"`
	Requirements bookingRequirements `json:"requirements"`
	Carrier      *carrierCheck       `json:"carrier,omitempty"`
	DoorsSource  string              `json:"doorsSource"`
	Doors        []doorOptions       `json:"doors"`
	Notes        []string            `json:"notes"`
	NextStep     string              `json:"nextStep"`
}

func (o appointmentOptions) summary() string {
	free := 0
	for _, d := range o.Doors {
		free += len(d.FreeWindows)
	}
	return fmt.Sprintf("%s %s %s..%s: %d door(s), %d free window(s); slots on %d min, window at most %d min",
		o.SiteID, o.Direction, o.WindowStart.Format(time.RFC3339), o.WindowEnd.Format(time.RFC3339),
		len(o.Doors), free, o.Requirements.SlotGranularityMinutes, o.Requirements.MaxWindowMinutes)
}
