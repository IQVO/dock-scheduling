package mcp

import (
	"time"

	"github.com/claudioed/dock-scheduling/internal/application/views"
)

// slotOut is a door and a half-open window.
type slotOut struct {
	DoorCode    string    `json:"doorCode"`
	WindowStart time.Time `json:"windowStart"`
	WindowEnd   time.Time `json:"windowEnd"`
}

// planRowOut is one appointment of a plan. A RESCHEDULE row has `to`, an
// UNPLACED row has `reason`; status and outcome say what the apply did.
type planRowOut struct {
	Position        int      `json:"position"`
	AppointmentID   string   `json:"appointmentId"`
	ExpectedVersion int64    `json:"expectedVersion"`
	Action          string   `json:"action"`
	Status          string   `json:"status"`
	From            slotOut  `json:"from"`
	To              *slotOut `json:"to"`
	Reason          *string  `json:"reason"`
	Outcome         *string  `json:"outcome"`
}

type planTriggerOut struct {
	DoorCode  string    `json:"doorCode"`
	From      time.Time `json:"from"`
	To        time.Time `json:"to"`
	ClosureID *string   `json:"closureId"`
}

type planSummaryOut struct {
	Rows       int `json:"rows"`
	Reschedule int `json:"reschedule"`
	Unplaced   int `json:"unplaced"`
	NoShow     int `json:"noShow"`
	Applied    int `json:"applied"`
	Failed     int `json:"failed"`
	Skipped    int `json:"skipped"`
}

// planOut is a stored plan (planId set) or the NO_ACTION answer (planId null).
type planOut struct {
	PlanID    *string         `json:"planId"`
	SiteID    string          `json:"siteId"`
	Kind      string          `json:"kind"`
	Status    string          `json:"status"`
	Trigger   *planTriggerOut `json:"trigger"`
	CreatedAt *time.Time      `json:"createdAt"`
	ExpiresAt *time.Time      `json:"expiresAt"`
	AppliedAt *time.Time      `json:"appliedAt"`
	Version   int64           `json:"version"`
	Summary   planSummaryOut  `json:"summary"`
	Rows      []planRowOut    `json:"rows"`
	Note      *string         `json:"note"`
}

func toPlan(v views.PlanView) planOut {
	out := planOut{
		PlanID: orNil(v.PlanID), SiteID: v.SiteID, Kind: v.Kind, Status: v.Status, AppliedAt: utcPtr(v.AppliedAt), Version: v.Version,
		Summary: planSummaryOut(v.Summary), Rows: make([]planRowOut, 0, len(v.Rows)), Note: orNil(v.Note),
	}
	if !v.CreatedAt.IsZero() {
		created, expires := v.CreatedAt.UTC(), v.ExpiresAt.UTC()
		out.CreatedAt, out.ExpiresAt = &created, &expires
	}
	if t := v.Trigger; t != nil {
		out.Trigger = &planTriggerOut{DoorCode: t.DoorCode, From: t.From.UTC(), To: t.To.UTC(), ClosureID: orNil(t.ClosureID)}
	}
	for _, r := range v.Rows {
		row := planRowOut{
			Position: r.Position, AppointmentID: r.AppointmentID, ExpectedVersion: r.ExpectedVersion, Action: r.Action, Status: r.Status,
			From:   slotOut{DoorCode: r.FromDoorCode, WindowStart: r.FromWindowStart.UTC(), WindowEnd: r.FromWindowEnd.UTC()},
			Reason: orNil(r.Reason), Outcome: orNil(r.Outcome),
		}
		if r.ToWindowStart != nil && r.ToWindowEnd != nil {
			row.To = &slotOut{DoorCode: r.ToDoorCode, WindowStart: r.ToWindowStart.UTC(), WindowEnd: r.ToWindowEnd.UTC()}
		}
		out.Rows = append(out.Rows, row)
	}
	return out
}
