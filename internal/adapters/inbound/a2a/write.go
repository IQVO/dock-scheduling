package a2a

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"log/slog"
	"time"

	"go.opentelemetry.io/otel/attribute"
	"go.opentelemetry.io/otel/trace"

	"github.com/claudioed/dock-scheduling/internal/application/usecases"
)

// Operations of book_or_reschedule_appointment.
const (
	operationBook       = "book"
	operationReschedule = "reschedule"
)

// attribution is what the write skill takes besides its business arguments:
// the idempotency key (REST's Idempotency-Key header) and the three optional
// attribution labels that become the event's `initiated_by`. The adapter, not
// the caller, stamps the surface: via is always a2a.
type attribution struct {
	IdempotencyKey string `json:"idempotencyKey"`
	ProposalID     string `json:"proposalId"`
	ApprovedBy     string `json:"approvedBy"`
	AgentID        string `json:"agentId"`
}

// bookArgs are the arguments of operation=book (the MCP book_appointment tool).
type bookArgs struct {
	Operation string `json:"operation"`
	attribution
	DoorCode           string   `json:"doorCode"`
	Direction          string   `json:"direction"`
	Carrier            string   `json:"carrier"`
	CarrierSCAC        string   `json:"carrierScac"`
	WindowStart        string   `json:"windowStart"`
	WindowEnd          string   `json:"windowEnd"`
	ASNNumbers         []string `json:"asnNumbers"`
	CPTID              string   `json:"cptId"`
	ShipmentRefs       []string `json:"shipmentRefs"`
	ExpectedSealNumber string   `json:"expectedSealNumber"`
}

// rescheduleArgs are the arguments of operation=reschedule (the MCP
// reschedule_appointment tool).
type rescheduleArgs struct {
	Operation string `json:"operation"`
	attribution
	AppointmentID   string `json:"appointmentId"`
	DoorCode        string `json:"doorCode"`
	WindowStart     string `json:"windowStart"`
	WindowEnd       string `json:"windowEnd"`
	ExpectedVersion int64  `json:"expectedVersion"`
}

// writeArgs holds the decoded arguments of exactly one operation.
type writeArgs struct {
	book       *bookArgs
	reschedule *rescheduleArgs
}

// parseWriteArgs reads the operation, then decodes the arguments strictly into
// THAT operation's shape: a name of the other operation (appointmentId on a
// book, carrier on a reschedule) is as unknown as a typo and is refused, never
// ignored, so a request can never be half-applied to the wrong operation.
func parseWriteArgs(raw json.RawMessage) (writeArgs, *problem) {
	var head struct {
		Operation string `json:"operation"`
	}
	if len(bytes.TrimSpace(raw)) == 0 {
		raw = []byte("{}")
	}
	if err := json.Unmarshal(raw, &head); err != nil {
		return writeArgs{}, problemInvalidArgument(fmt.Sprintf("arguments of %s: %v", skillBookOrReschedule, err))
	}
	switch head.Operation {
	case operationBook:
		var args bookArgs
		if prob := decodeArguments(raw, &args, fmt.Sprintf("operation %q", operationBook)); prob != nil {
			return writeArgs{}, prob
		}
		return writeArgs{book: &args}, nil
	case operationReschedule:
		var args rescheduleArgs
		if prob := decodeArguments(raw, &args, fmt.Sprintf("operation %q", operationReschedule)); prob != nil {
			return writeArgs{}, prob
		}
		return writeArgs{reschedule: &args}, nil
	case "":
		return writeArgs{}, problemInvalidArgument(fmt.Sprintf("operation is required: %q or %q", operationBook, operationReschedule))
	default:
		return writeArgs{}, problemInvalidArgument(fmt.Sprintf("operation must be %q or %q, got %q", operationBook, operationReschedule, head.Operation))
	}
}

// command builds the use case command of operation=book, refusing what the
// adapter refuses before any use case runs (a bad timestamp).
func (a *bookArgs) command() (usecases.BookCommand, error) {
	start, err := parseTimestamp("windowStart", a.WindowStart)
	if err != nil {
		return usecases.BookCommand{}, err
	}
	end, err := parseTimestamp("windowEnd", a.WindowEnd)
	if err != nil {
		return usecases.BookCommand{}, err
	}
	return usecases.BookCommand{
		DoorCode: a.DoorCode, Direction: a.Direction, Carrier: a.Carrier, CarrierSCAC: a.CarrierSCAC,
		WindowStart: start, WindowEnd: end, ASNNumbers: a.ASNNumbers, CPTID: a.CPTID, ShipmentRefs: a.ShipmentRefs,
		ExpectedSealNumber: a.ExpectedSealNumber,
	}, nil
}

// command builds the use case command of operation=reschedule.
func (a *rescheduleArgs) command() (usecases.RescheduleCommand, error) {
	if err := requireText("appointmentId", a.AppointmentID); err != nil {
		return usecases.RescheduleCommand{}, err
	}
	if a.ExpectedVersion < 0 {
		return usecases.RescheduleCommand{}, argError("expectedVersion must not be negative")
	}
	start, err := parseTimestamp("windowStart", a.WindowStart)
	if err != nil {
		return usecases.RescheduleCommand{}, err
	}
	end, err := parseTimestamp("windowEnd", a.WindowEnd)
	if err != nil {
		return usecases.RescheduleCommand{}, err
	}
	return usecases.RescheduleCommand{
		AppointmentID: a.AppointmentID, DoorCode: a.DoorCode, WindowStart: start, WindowEnd: end, ExpectedVersion: a.ExpectedVersion,
	}, nil
}

// initiatedBy echoes the attribution a write recorded: the surface (always a2a
// here, set by the adapter) and the caller's optional labels.
type initiatedBy struct {
	Via        string `json:"via"`
	ProposalID string `json:"proposalId,omitempty"`
	ApprovedBy string `json:"approvedBy,omitempty"`
	AgentID    string `json:"agentId,omitempty"`
}

func toInitiatedBy(i usecases.Initiator) initiatedBy {
	return initiatedBy{Via: string(i.Via()), ProposalID: i.ProposalID(), ApprovedBy: i.ApprovedBy(), AgentID: i.AgentID()}
}

// appointmentChange is the DTO of the book_or_reschedule_appointment skill: the
// appointment as the use case left it, the attribution recorded, and whether
// the answer is the stored one of an earlier call with the same key.
type appointmentChange struct {
	Operation   string          `json:"operation"`
	Appointment appointmentView `json:"appointment"`
	InitiatedBy initiatedBy     `json:"initiatedBy"`
	// Replayed is true when the answer is the stored one of an earlier call
	// with the same idempotencyKey: nothing was written this time.
	Replayed bool `json:"replayed"`
}

func (c appointmentChange) summary() string {
	verb := "booked"
	if c.Operation == operationReschedule {
		verb = "rescheduled"
	}
	a := c.Appointment
	text := fmt.Sprintf("%s %s on %s %s..%s (%s, version %d)", verb, a.AppointmentID, a.DoorCode,
		a.WindowStart.Format(time.RFC3339), a.WindowEnd.Format(time.RFC3339), a.State, a.Version)
	if c.Replayed {
		text += "; replayed: the stored answer of this idempotencyKey, nothing was written again"
	}
	return text
}

// bookOrReschedule is the single state-changing delegation: it runs the SAME
// use cases as the MCP tools book_appointment and reschedule_appointment, in
// the same idempotency guard, so the invariants (no overlap, hours, closures,
// flow, ASN uniqueness, the carrier registry, the state machine) and the
// transactional outbox behave identically whichever protocol the caller came
// through.
func (d Deps) bookOrReschedule(ctx context.Context, raw json.RawMessage) (appointmentChange, *problem) {
	args, prob := parseWriteArgs(raw)
	if prob != nil {
		return appointmentChange{}, prob
	}
	var (
		out appointmentChange
		err error
	)
	if args.book != nil {
		out, err = d.book(ctx, args.book)
	} else {
		out, err = d.reschedule(ctx, args.reschedule)
	}
	if err != nil {
		return appointmentChange{}, problemFromError(ctx, err)
	}
	return out, nil
}

func (d Deps) book(ctx context.Context, in *bookArgs) (appointmentChange, error) {
	cmd, err := in.command()
	if err != nil {
		return appointmentChange{}, err
	}
	return d.write(ctx, "book_appointment", in.attribution, cmd, func(ctx context.Context) (appointmentChange, error) {
		v, err := d.Service.BookAppointment(ctx, cmd)
		return appointmentChange{Operation: operationBook, Appointment: toAppointment(v)}, err
	})
}

func (d Deps) reschedule(ctx context.Context, in *rescheduleArgs) (appointmentChange, error) {
	cmd, err := in.command()
	if err != nil {
		return appointmentChange{}, err
	}
	return d.write(ctx, "reschedule_appointment", in.attribution, cmd, func(ctx context.Context) (appointmentChange, error) {
		v, err := d.Service.RescheduleAppointment(ctx, cmd)
		return appointmentChange{Operation: operationReschedule, Appointment: toAppointment(v)}, err
	})
}

// fingerprintPrefix namespaces the A2A fingerprints inside the shared
// idempotency_keys table: the same key used on the MCP surface with the same
// arguments is another request here (idempotency-key-reused), because the
// stored answer of an MCP write is an MCP-shaped body.
const fingerprintPrefix = "a2a."

// write runs one state-changing skill operation with the cross-cutting rules of
// every agent write, exactly as the MCP write path does (tools_write.go): key
// shape, initiator, REST-equivalent idempotency, audit log. args is what the
// fingerprint covers (the business arguments, not the key or the labels); run
// executes the use case with the initiator in its context, from which the
// outbox publisher stamps `initiated_by` on the events of the same unit of work.
func (d Deps) write(ctx context.Context, tool string, att attribution, args any, run func(ctx context.Context) (appointmentChange, error)) (appointmentChange, error) {
	if err := usecases.ValidateIdempotencyKey(att.IdempotencyKey); err != nil {
		return appointmentChange{}, err
	}
	initiator, err := usecases.NewInitiator(usecases.ViaA2A, att.ProposalID, att.ApprovedBy, att.AgentID)
	if err != nil {
		return appointmentChange{}, err
	}
	fp, err := usecases.Fingerprint(fingerprintPrefix+tool, args)
	if err != nil {
		return appointmentChange{}, err
	}
	trace.SpanFromContext(ctx).SetAttributes(
		attribute.String("initiated_by.via", string(initiator.Via())),
		attribute.String("initiated_by.agent_id", initiator.AgentID()),
		attribute.String("initiated_by.proposal_id", initiator.ProposalID()),
		attribute.String("initiated_by.approved_by", initiator.ApprovedBy()),
	)
	outcome, err := d.Idempotency.Do(ctx, att.IdempotencyKey, fp, func(ctx context.Context) ([]byte, error) {
		out, err := run(usecases.WithInitiator(ctx, initiator))
		if err != nil {
			return nil, err
		}
		out.InitiatedBy = toInitiatedBy(initiator)
		return json.Marshal(out)
	}, classify)
	if err != nil {
		return appointmentChange{}, err
	}
	var out appointmentChange
	if err := json.Unmarshal(outcome.Body, &out); err != nil {
		return appointmentChange{}, errors.New("the stored answer of the idempotency key is unreadable")
	}
	out.Replayed = outcome.Replayed
	trace.SpanFromContext(ctx).SetAttributes(attribute.Bool("idempotency.replayed", outcome.Replayed))
	slog.InfoContext(ctx, "a2a write", "tool", tool, "appointment_id", out.Appointment.AppointmentID, "state", out.Appointment.State,
		"via", string(initiator.Via()), "agent_id", logReplacer.Replace(initiator.AgentID()),
		"proposal_id", logReplacer.Replace(initiator.ProposalID()), "approved_by", logReplacer.Replace(initiator.ApprovedBy()), "replayed", outcome.Replayed)
	return out, nil
}
