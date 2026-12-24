// Package a2a is the inbound Agent2Agent adapter of dock-scheduling: a third
// driving adapter over the SAME application-layer use cases the REST and MCP
// adapters use (docs/adr/0015), built on the official A2A Go SDK
// (a2aproject/a2a-go/v2) and speaking JSON-RPC 2.0 over HTTP, with the Agent
// Card served at the well-known path.
//
// A2A is the DELEGATION channel between agents: a client sends a goal-shaped
// skill request as a structured message part and this agent answers from its
// own state through its own use cases. It is not a data-sync channel: facts
// between contexts still travel exclusively as CloudEvents on Kafka, including
// the events of the write skill, which leave through the transactional outbox
// exactly as a REST or MCP booking does (ADR 0005).
//
// Two skills, nothing else (the fleet two-skill rule): appointment_options
// (L1, reads the calendar rules and the free door windows) and
// book_or_reschedule_appointment (L3, the same use cases as the MCP tools
// book_appointment and reschedule_appointment, with their idempotency guard and
// attribution). Cancellation, ETA reports, the carrier registry, door calendar
// settings and every yard fact stay on REST, MCP or Kafka.
//
// Like the MCP adapter, this package depends inward on the application layer
// and the domain only -- never on an outbound adapter or a sibling inbound
// adapter -- and nothing depends on it (TestA2AAdapterDependencyRule). The
// composition root cmd/a2a wires concrete adapters into the use cases. There is
// no auth of any kind (fleet-wide revert 2026-09-11).
package a2a

import (
	"context"
	"iter"
	"net/http"
	"time"

	"github.com/a2aproject/a2a-go/v2/a2a"
	"github.com/a2aproject/a2a-go/v2/a2asrv"

	"github.com/claudioed/dock-scheduling/internal/application/repository"
	"github.com/claudioed/dock-scheduling/internal/application/usecases"
	"github.com/claudioed/dock-scheduling/internal/application/views"
)

// contentTypeJSON is the structured content mode this agent accepts and emits.
const contentTypeJSON = "application/json"

// Config carries the deployment-specific identity of this agent: the absolute
// URL clients use to reach its JSON-RPC endpoint (advertised on the Agent Card)
// and the card version. It is supplied by the composition root from
// A2A_AGENT_URL; the card MUST advertise a URL the fleet's agent clients can
// dial (in-cluster: http://<release>-a2a.<ns>.svc.cluster.local:8093/).
type Config struct {
	AgentURL string
	Version  string
}

// Service is the slice of the application's use cases the two skills drive:
// *usecases.Service satisfies it, and so does a test double. Every method is
// one the MCP adapter calls too, with the same meaning (the four reads of the
// plan_dock_booking procedure and the two writes book_appointment and
// reschedule_appointment). TestServiceSeamIsExactlyTheContractSurface pins the
// method set: a write beyond these two is a contract change, not a refactor.
type Service interface {
	GetDockCalendar(ctx context.Context, siteID string) (views.DockCalendarView, error)
	GetDoorAvailability(ctx context.Context, doorCode string, from, to time.Time, minutes int) (views.DoorAvailabilityView, error)
	ListAppointments(ctx context.Context, f repository.AppointmentFilter, limit int, cursor string) (views.AppointmentPage, error)
	GetCarrier(ctx context.Context, scac string) (views.CarrierView, error)

	BookAppointment(ctx context.Context, cmd usecases.BookCommand) (views.AppointmentView, error)
	RescheduleAppointment(ctx context.Context, cmd usecases.RescheduleCommand) (views.AppointmentView, error)
}

// Idempotent runs a write at most once per idempotency key: *usecases.Idempotency
// satisfies it (the guard of the MCP write tools, ADR 0007 and ADR 0014).
type Idempotent interface {
	Do(ctx context.Context, key, fingerprint string, work func(ctx context.Context) ([]byte, error), classify usecases.Failure) (usecases.Outcome, error)
}

var (
	_ Service    = (*usecases.Service)(nil)
	_ Idempotent = usecases.Idempotency{}
)

// Deps is everything the A2A skills need, injected by the composition root. It
// carries the SAME use cases and idempotency guard the MCP adapter gets; the
// adapter never constructs an outbound adapter itself.
type Deps struct {
	Service     Service
	Idempotency Idempotent
}

// Card builds this agent's Agent Card (ADR 0015). The surface is two curated,
// goal-shaped skills -- not one skill per endpoint -- each derived from MCP
// tools that already exist, so the write gate holds: nothing is exposed here
// that the MCP surface does not already expose. Each skill declares its
// authority level as a tag (authority:L1 / authority:L3, Agentic Standard v2).
// The card declares no security schemes on purpose: this surface is
// unauthenticated by the same fleet-wide decision as REST and MCP.
func Card(cfg Config) *a2a.AgentCard {
	return &a2a.AgentCard{
		Name: "dock-scheduling",
		Description: "Dock Scheduling agent for the warehouse yard domain: it owns the door calendar of every site. It answers what a visit needs to be booked " +
			"(slot granularity, maximum window, hours, closures, the references the direction requires, whether the carrier may book) and which windows are free on the doors, " +
			"and it books or reschedules a carrier visit on a dock door when a person has confirmed the exact window and door. It answers from this context's own calendar and " +
			"local copies; it never records an arrival, a check-in or a door release (those are yard-management facts), and cancellations, ETA reports and the carrier registry stay on REST and MCP.",
		Version: cfg.Version,
		Provider: &a2a.AgentProvider{
			Org: "IQVO",
			URL: "https://github.com/IQVO/dock-scheduling",
		},
		SupportedInterfaces: []*a2a.AgentInterface{
			a2a.NewAgentInterface(cfg.AgentURL, a2a.TransportProtocolJSONRPC),
		},
		DefaultInputModes:  []string{contentTypeJSON, "text/plain"},
		DefaultOutputModes: []string{contentTypeJSON, "text/plain"},
		Capabilities:       a2a.AgentCapabilities{Streaming: false},
		Skills: []a2a.AgentSkill{
			{
				ID:   skillAppointmentOptions,
				Name: "Appointment options for a site, direction and window",
				Description: "Read (L1): everything needed to book a dock visit in one call. Arguments: siteId, direction (INBOUND or OUTBOUND), windowStart and windowEnd (RFC 3339, at most 14 days) are required; " +
					"doorCodes (at most 10 candidate doors), minutes (1..240, the shortest free window wanted) and carrierScac are optional. Answers the site's booking rules (slot granularity, maximum window, " +
					"arrival tolerance, operating hours, the closures overlapping the window, the references the direction requires), whether the carrier may book (a SUSPENDED carrier cannot) and, per door, the free windows " +
					"already cut to hours, closures and bookings. Without doorCodes the doors are the ones the site's calendar and its appointments in the window show; name doorCodes for a door that has neither. " +
					"A door whose flow does not take the direction is refused at booking (door-flow-mismatch). Persists nothing.",
				Tags:       []string{"dock", "appointment", "read", "authority:L1"},
				InputModes: []string{contentTypeJSON},
				Examples: []string{
					`{"skill":"appointment_options","arguments":{"siteId":"WH1","direction":"INBOUND","windowStart":"2030-01-07T08:00:00Z","windowEnd":"2030-01-07T16:00:00Z","carrierScac":"ACMF"}}`,
				},
			},
			{
				ID:   skillBookOrReschedule,
				Name: "Book or reschedule a carrier appointment",
				Description: "Write (L3): books a carrier visit on a dock door (operation=book) or moves a BOOKED appointment to another window and/or door (operation=reschedule), through the same use cases, " +
					"transactional outbox and idempotency guard as the MCP tools book_appointment and reschedule_appointment. Call it only after a human confirmed the exact window and door (the confirmation is held by the client, not by this agent). " +
					"Every call needs an idempotencyKey (1..128 printable ASCII characters): retry with the SAME key and arguments to get the stored answer, never a second change; the same key with other arguments is refused. " +
					"Optional attribution labels proposalId, approvedBy and agentId (each at most 128 characters) are recorded as initiated_by on the published facts; the agent surface (a2a) is stamped by this agent. " +
					"book takes doorCode, direction, carrier, windowStart, windowEnd and, by direction, asnNumbers (INBOUND) or cptId or shipmentRefs (OUTBOUND), plus optional carrierScac and expectedSealNumber. " +
					"reschedule takes appointmentId, windowStart, windowEnd and optional doorCode (omit to keep the door) and expectedVersion (refused as precondition-failed when stale). " +
					"An argument of the other operation is refused, never ignored. NOT blindly retryable without the same idempotencyKey.",
				Tags:       []string{"dock", "appointment", "write", "authority:L3"},
				InputModes: []string{contentTypeJSON},
				Examples: []string{
					`{"skill":"book_or_reschedule_appointment","arguments":{"operation":"book","idempotencyKey":"req-1","approvedBy":"planner-1","agentId":"carrier-agent","doorCode":"WH1-DOCK-IN-01","direction":"INBOUND","carrier":"ACME Freight","carrierScac":"ACMF","windowStart":"2030-01-07T08:00:00Z","windowEnd":"2030-01-07T09:00:00Z","asnNumbers":["ASN-1"]}}`,
					`{"skill":"book_or_reschedule_appointment","arguments":{"operation":"reschedule","idempotencyKey":"req-2","approvedBy":"planner-1","appointmentId":"appt-123e4567-e89b-12d3-a456-426614174000","windowStart":"2030-01-07T10:00:00Z","windowEnd":"2030-01-07T11:00:00Z","expectedVersion":1}}`,
				},
			},
		},
	}
}

// NewExecutor returns the AgentExecutor that maps an incoming message to a
// skill and answers with a single agent Message (a message-only agent in A2A
// terms): both skills are transactional request/response work, so there is no
// long-running Task lifecycle to track. The response carries the caller's
// contextId (and taskId when the client referenced one) so a delegating saga
// can group its interactions.
func NewExecutor(deps Deps) a2asrv.AgentExecutor {
	return a2asrv.AgentExecutorFunc(func(ctx context.Context, ec *a2asrv.ExecutorContext) iter.Seq2[a2a.Event, error] {
		return func(yield func(a2a.Event, error) bool) {
			yield(answer(ctx, deps, ec), nil)
		}
	})
}

// Handler wires the executor into the transport-agnostic A2A request handler
// and wraps it in the JSON-RPC 2.0 HTTP handler -- the only transport this
// agent ships (ADR 0015).
func Handler(executor a2asrv.AgentExecutor) http.Handler {
	return a2asrv.NewJSONRPCHandler(a2asrv.NewHandler(executor))
}
