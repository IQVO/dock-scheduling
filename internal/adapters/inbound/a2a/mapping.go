package a2a

import (
	"context"
	"errors"
	"fmt"
	"log/slog"
	"net/http"
	"strings"
	"time"

	"github.com/claudioed/dock-scheduling/internal/application/errdesc"

	"github.com/claudioed/dock-scheduling/internal/application/ports"
	"github.com/claudioed/dock-scheduling/internal/application/usecases"
	"github.com/claudioed/dock-scheduling/internal/application/views"
	"github.com/claudioed/dock-scheduling/internal/domain/carrier"
	"github.com/claudioed/dock-scheduling/internal/domain/dockappointment"
	"github.com/claudioed/dock-scheduling/internal/domain/dockcalendar"
	"github.com/claudioed/dock-scheduling/internal/domain/shared"
)

// problemBaseURI is the namespace of this service's RFC 7807 "type" URIs. It
// is the SAME namespace the REST adapter uses (internal/adapters/inbound/http
// errors.go), so a delegating agent sees the identical type for the identical
// rejection whichever protocol it came through.
const problemBaseURI = "https://errors.dock-scheduling.warehouse-systems.dev/"

// problem is the RFC 7807-shaped rejection an agent client receives instead of
// a result: domain rejections and request-shape failures are business
// answers, not transport errors, so they travel in the message envelope.
type problem struct {
	Type   string `json:"type"`
	Title  string `json:"title"`
	Detail string `json:"detail"`
	Status int    `json:"status"`
}

// summary renders the one-line form used for the reply's text part.
func (p *problem) summary() string {
	return fmt.Sprintf("%s (%d): %s", p.Title, p.Status, p.Detail)
}

func newProblem(status int, slug, title, detail string) *problem {
	return &problem{Type: problemBaseURI + slug, Title: title, Detail: detail, Status: status}
}

func problemMalformedRequest(detail string) *problem {
	return newProblem(http.StatusBadRequest, "malformed-skill-request", "Malformed skill request", detail)
}

func problemUnknownSkill(skill string) *problem {
	return newProblem(http.StatusBadRequest, "unknown-skill", "Unknown skill",
		fmt.Sprintf("skill %q is not offered by this agent; the Agent Card lists the supported skills", skill))
}

func problemInvalidArgument(detail string) *problem {
	return newProblem(http.StatusBadRequest, "invalid-argument", "Invalid skill argument", detail)
}

// errInvalidArgument marks an argument the adapter itself refuses before any
// use case runs (a timestamp that is not RFC 3339, an operation it does not
// know).
var errInvalidArgument = errors.New("invalid argument")

// argError builds an invalid-argument refusal.
func argError(format string, a ...any) error {
	return fmt.Errorf("%w: %s", errInvalidArgument, fmt.Sprintf(format, a...))
}

// replayClass is what the idempotency guard of the write skill does with the
// refusal of a problem type (docs/adr/0014): a FINAL refusal is stored under
// the key and replayed, a RETRYABLE one is answered but never stored (the key
// is released and the same call runs again). The catalogue holds the SAME
// class as the REST catalogue for the same slug (TestCatalogueMatchesTheRestCatalogue).
type replayClass uint8

const (
	// replayUnset is the zero value: no class. No catalogue entry may have it.
	replayUnset replayClass = iota
	replayFinal
	replayRetryable
)

func (c replayClass) String() string {
	switch c {
	case replayFinal:
		return "FINAL"
	case replayRetryable:
		return "RETRYABLE"
	}
	return "UNSET"
}

// catalogEntry pins one typed error to the (status, slug, title, replay class)
// the REST adapter answers it with. name is the source spelling of target and
// the key of the parity test against REST.
type catalogEntry struct {
	name   string
	target error
	status int
	slug   string
	title  string
	replay replayClass
}

const (
	badRequest   = http.StatusBadRequest
	notFound     = http.StatusNotFound
	conflict     = http.StatusConflict
	precondition = http.StatusPreconditionFailed
	unprocess    = http.StatusUnprocessableEntity
)

// problemCatalog is the subset of the REST adapter's problem catalogue
// (internal/adapters/inbound/http/errors.go) reachable from the two skills,
// with the SAME status classification, titles and replay classes: 400 for the
// request itself, 404 for a missing resource, 409 for conflicts and illegal
// states, 412 for a stale expectedVersion, 422 for value and reference rules.
// The five adapter-owned entries at the top have no REST twin by design (REST
// answers them as headers and path parameters). Order is the match order.
func problemCatalog() []catalogEntry {
	return []catalogEntry{
		{"errInvalidArgument", errInvalidArgument, badRequest, "invalid-argument", "Invalid skill argument", replayFinal},
		{"usecases.ErrIdempotencyKeyRequired", usecases.ErrIdempotencyKeyRequired, badRequest, "idempotency-key-required", "idempotencyKey is required", replayFinal},
		{"usecases.ErrIdempotencyKeyInvalid", usecases.ErrIdempotencyKeyInvalid, badRequest, "idempotency-key-invalid", "idempotencyKey is invalid", replayFinal},
		{"usecases.ErrIdempotencyKeyReused", usecases.ErrIdempotencyKeyReused, conflict, "idempotency-key-reused", "idempotencyKey was already used with a different request", replayFinal},
		{"usecases.ErrInvalidInitiator", usecases.ErrInvalidInitiator, unprocess, "invalid-initiator", "Attribution labels are invalid", replayFinal},
		{"dockappointment.ErrInvalidAppointmentID", dockappointment.ErrInvalidAppointmentID, badRequest, "invalid-appointment-id", "Appointment id is invalid", replayFinal},

		{"usecases.ErrInvalidAvailabilityQuery", usecases.ErrInvalidAvailabilityQuery, badRequest, "invalid-availability-query", "Availability query is invalid", replayFinal},
		{"ports.ErrNotFound", ports.ErrNotFound, notFound, "appointment-not-found", "Appointment not found", replayFinal},
		{"usecases.ErrDoorNotFound", usecases.ErrDoorNotFound, notFound, "door-not-found", "Door not found", replayRetryable},
		{"usecases.ErrPreconditionFailed", usecases.ErrPreconditionFailed, precondition, "precondition-failed", "Precondition failed", replayFinal},

		{"dockappointment.ErrDoorDoubleBooked", dockappointment.ErrDoorDoubleBooked, conflict, "door-double-booked", "Door is already booked in an overlapping window", replayRetryable},
		{"dockcalendar.ErrDoorUnavailable", dockcalendar.ErrDoorUnavailable, conflict, "door-unavailable", "The door is closed in this window", replayRetryable},
		{"dockappointment.ErrAsnAlreadyScheduled", dockappointment.ErrAsnAlreadyScheduled, conflict, "asn-already-scheduled", "An ASN is already on an active appointment", replayRetryable},
		{"dockappointment.ErrIllegalTransition", dockappointment.ErrIllegalTransition, conflict, "illegal-transition", "The command is not legal in the current state", replayFinal},
		{"dockappointment.ErrConcurrentUpdate", dockappointment.ErrConcurrentUpdate, conflict, "concurrent-update", "The appointment was modified by another request; re-fetch the latest version and retry", replayRetryable},
		{"carrier.ErrCarrierSuspended", carrier.ErrCarrierSuspended, conflict, "carrier-suspended", "The carrier is suspended and may not book", replayRetryable},

		{"shared.ErrInvalidDoorCode", shared.ErrInvalidDoorCode, unprocess, "invalid-door-code", "Door code is invalid", replayFinal},
		{"shared.ErrInvalidSiteID", shared.ErrInvalidSiteID, unprocess, "invalid-site-id", "Site id is invalid", replayFinal},
		{"shared.ErrInvalidCarrier", shared.ErrInvalidCarrier, unprocess, "invalid-carrier", "Carrier is invalid", replayFinal},
		{"shared.ErrInvalidDirection", shared.ErrInvalidDirection, unprocess, "invalid-direction", "Direction is invalid", replayFinal},
		{"dockappointment.ErrInvalidWindow", dockappointment.ErrInvalidWindow, unprocess, "invalid-window", "Window is invalid", replayFinal},
		{"dockappointment.ErrWindowInPast", dockappointment.ErrWindowInPast, unprocess, "window-in-past", "Window starts in the past", replayRetryable},
		{"dockappointment.ErrUnknownDoor", dockappointment.ErrUnknownDoor, unprocess, "unknown-door", "Door is not a known dock slot", replayRetryable},
		{"dockappointment.ErrDoorFlowMismatch", dockappointment.ErrDoorFlowMismatch, unprocess, "door-flow-mismatch", "The door does not take this direction", replayRetryable},
		{"dockappointment.ErrUnknownAsn", dockappointment.ErrUnknownAsn, unprocess, "unknown-asn", "An ASN is unknown or cancelled", replayRetryable},
		{"dockappointment.ErrMissingOutboundRef", dockappointment.ErrMissingOutboundRef, unprocess, "missing-outbound-ref", "Outbound appointment names no cutoff or shipment", replayFinal},
		{"dockappointment.ErrDuplicateAsn", dockappointment.ErrDuplicateAsn, unprocess, "duplicate-asn", "ASN numbers must be distinct", replayFinal},
		{"dockappointment.ErrInvalidRefs", dockappointment.ErrInvalidRefs, unprocess, "invalid-refs", "References do not fit the direction", replayFinal},
		{"carrier.ErrInvalidScac", carrier.ErrInvalidScac, unprocess, "invalid-scac", "SCAC is invalid", replayFinal},
	}
}

func entryFor(err error) (catalogEntry, bool) {
	for _, entry := range problemCatalog() {
		if errors.Is(err, entry.target) {
			return entry, true
		}
	}
	return catalogEntry{}, false
}

func entryBySlug(slug string) (catalogEntry, bool) {
	for _, entry := range problemCatalog() {
		if entry.slug == slug {
			return entry, true
		}
	}
	return catalogEntry{}, false
}

// classify is the usecases.Failure of the idempotent writes (ADR 0014): a typed
// refusal whose replay class is FINAL is stored as the answer of the key and
// replayed, like REST stores its FINAL 4xx; a RETRYABLE refusal is answered but
// never stored (ok=false releases the key, exactly as the REST middleware
// releases it); anything untyped is never stored either.
func classify(err error) (slug, detail string, ok bool) {
	if entry, found := entryFor(err); found {
		return entry.slug, detailOf(err), entry.replay == replayFinal
	}
	return "", "", false
}

// detailOf is the text an agent reads for a typed error: the use case's own
// message, without the internal sentinel prefix of an adapter-owned refusal.
func detailOf(err error) string {
	return strings.TrimPrefix(err.Error(), errInvalidArgument.Error()+": ")
}

// problemFromError maps a use case error to a problem answer, using the SAME
// classification as the REST adapter so a delegating agent sees the outcome a
// REST caller would. Domain rejections are EXPECTED business outcomes and are
// answered as RFC 7807-shaped problems; anything unrecognised is an internal
// failure, still answered as a problem -- status 500, infrastructure detail
// withheld and logged on one line -- so the calling agent always receives a
// structured, machine-readable result.
func problemFromError(ctx context.Context, err error) *problem {
	var replayed *usecases.ReplayedFailure
	if errors.As(err, &replayed) {
		if entry, ok := entryBySlug(replayed.Slug); ok {
			return newProblem(entry.status, entry.slug, entry.title, replayed.Detail)
		}
		return newProblem(unprocess, replayed.Slug, "Request refused", replayed.Detail)
	}
	if entry, ok := entryFor(err); ok {
		return newProblem(entry.status, entry.slug, entry.title, detailOf(err))
	}
	slog.ErrorContext(ctx, "a2a skill failed with an unexpected error", "error", logReplacer.Replace(errdesc.Safe(err)))
	return newProblem(http.StatusInternalServerError, "internal-error", "An unexpected internal error occurred",
		"the skill failed; see server logs (trace id in the response metadata)")
}

// envelope is the structured payload of every skill answer: exactly one of
// Data (a skill DTO) or Problem (why there is no result), plus the skill id
// the answer belongs to.
type envelope struct {
	Skill   string   `json:"skill"`
	Data    skillDTO `json:"data,omitempty"`
	Problem *problem `json:"problem,omitempty"`
}

// skillDTO is the union of the skill result DTOs. A2A parts are
// machine-readable JSON; each skill fills its own field and summary, keeping
// the envelope flat and versioned as one contract.
type skillDTO struct {
	AppointmentOptions *appointmentOptions `json:"appointmentOptions,omitempty"`
	AppointmentChange  *appointmentChange  `json:"appointmentChange,omitempty"`
	summary            string
}

// Summary is the human-readable one-liner for the reply's text part.
func (s skillDTO) Summary() string { return s.summary }

// --- appointment views (the shape of the REST and MCP bodies) ---------------

type etaView struct {
	EtaAt      time.Time `json:"etaAt"`
	ReportedAt time.Time `json:"reportedAt"`
	Source     string    `json:"source"`
}

type arrivalView struct {
	CheckedInAt *time.Time `json:"checkedInAt"`
	Status      string     `json:"status"`
	VisitID     *string    `json:"visitId"`
	Implicit    bool       `json:"implicit"`
}

// appointmentView is one appointment as REST and MCP show it (camelCase, UTC
// RFC 3339 times, null for an absent optional value). Domain aggregates never
// cross the message boundary.
type appointmentView struct {
	AppointmentID      string       `json:"appointmentId"`
	SiteID             string       `json:"siteId"`
	Direction          string       `json:"direction"`
	DoorCode           string       `json:"doorCode"`
	Carrier            string       `json:"carrier"`
	CarrierSCAC        *string      `json:"carrierScac"`
	WindowStart        time.Time    `json:"windowStart"`
	WindowEnd          time.Time    `json:"windowEnd"`
	ASNNumbers         []string     `json:"asnNumbers"`
	CPTID              *string      `json:"cptId"`
	ShipmentRefs       []string     `json:"shipmentRefs"`
	ExpectedSealNumber *string      `json:"expectedSealNumber"`
	Provenance         string       `json:"provenance"`
	State              string       `json:"state"`
	Version            int64        `json:"version"`
	Eta                *etaView     `json:"eta"`
	Arrival            *arrivalView `json:"arrival"`
	AtRisk             bool         `json:"atRisk"`
	AtRiskCause        *string      `json:"atRiskCause"`
	CompletedAt        *time.Time   `json:"completedAt"`
	CancellationReason *string      `json:"cancellationReason"`
	CreatedAt          time.Time    `json:"createdAt"`
	UpdatedAt          time.Time    `json:"updatedAt"`
}

func orNil(s string) *string {
	if s == "" {
		return nil
	}
	return &s
}

func nonNil(s []string) []string {
	if s == nil {
		return []string{}
	}
	return s
}

func utcPtr(t *time.Time) *time.Time {
	if t == nil {
		return nil
	}
	u := t.UTC()
	return &u
}

func toAppointment(v views.AppointmentView) appointmentView {
	out := appointmentView{
		AppointmentID: v.AppointmentID, SiteID: v.SiteID, Direction: v.Direction, DoorCode: v.DoorCode, Carrier: v.Carrier,
		CarrierSCAC: orNil(v.CarrierSCAC), WindowStart: v.WindowStart.UTC(), WindowEnd: v.WindowEnd.UTC(), ASNNumbers: nonNil(v.ASNNumbers),
		CPTID: orNil(v.CPTID), ShipmentRefs: nonNil(v.ShipmentRefs), ExpectedSealNumber: orNil(v.ExpectedSealNumber),
		Provenance: v.Provenance, State: v.State, Version: v.Version, AtRisk: v.AtRisk, AtRiskCause: orNil(v.AtRiskCause),
		CompletedAt: utcPtr(v.CompletedAt), CancellationReason: orNil(v.CancellationReason),
		CreatedAt: v.CreatedAt.UTC(), UpdatedAt: v.UpdatedAt.UTC(),
	}
	if e := v.Eta; e != nil {
		out.Eta = &etaView{EtaAt: e.EtaAt.UTC(), ReportedAt: e.ReportedAt.UTC(), Source: e.Source}
	}
	if a := v.Arrival; a != nil {
		arrival := &arrivalView{Status: a.Status, VisitID: orNil(a.VisitID), Implicit: a.Implicit}
		if !a.CheckedInAt.IsZero() {
			at := a.CheckedInAt.UTC()
			arrival.CheckedInAt = &at
		}
		out.Arrival = arrival
	}
	return out
}
