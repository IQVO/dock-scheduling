package outbox_test

import (
	"testing"

	"github.com/claudioed/dock-scheduling/internal/application/outbox"
	"github.com/claudioed/dock-scheduling/internal/domain/dockappointment"
	"github.com/claudioed/dock-scheduling/internal/domain/shared"
)

// The facts an agent write can raise carry the optional initiated_by object
// (fleet rule agent-authority, ADR 0016); REST writes and policies carry none.

func agentFacts() map[string]dockappointment.Event {
	h := header(shared.Inbound)
	return map[string]dockappointment.Event{
		"booked":      dockappointment.BookedEvent{Header: h, Direction: shared.Inbound, DoorCode: doorA, WindowStart: at(8), WindowEnd: at(9)},
		"rescheduled": dockappointment.RescheduledEvent{Header: h, DoorCode: doorB, PreviousDoorCode: doorA, WindowStart: at(9), WindowEnd: at(10)},
		"cancelled":   dockappointment.CancelledEvent{Header: h, DoorCode: doorA, Reason: dockappointment.SiteRequest},
		"no_show":     dockappointment.NoShowEvent{Header: h, DoorCode: doorA, Direction: shared.Inbound, WindowEnd: at(9)},
		"at_risk":     dockappointment.AtRisk{Header: h, DoorCode: doorA, Cause: dockappointment.LateEta, WindowStart: at(8), WindowEnd: at(9)},
	}
}

func TestAnAgentFactCarriesInitiatedByAndAnUnattributedOneDoesNot(t *testing.T) {
	by := &outbox.InitiatedBy{Via: "a2a", ProposalID: "plan-1", ApprovedBy: "lead-7", AgentID: "ops-agent"}
	for name, e := range agentFacts() {
		t.Run(name, func(t *testing.T) {
			v, err := outbox.AppointmentFactData(e, nil, by)
			got := render(t, v, err)
			stamp, _ := got["initiated_by"].(map[string]any)
			if stamp["via"] != "a2a" || stamp["proposal_id"] != "plan-1" || stamp["approved_by"] != "lead-7" || stamp["agent_id"] != "ops-agent" {
				t.Errorf("initiated_by = %v, want via a2a and the three labels", got["initiated_by"])
			}
			v, err = outbox.AppointmentFactData(e, nil, nil)
			if _, present := render(t, v, err)["initiated_by"]; present {
				t.Error("a fact with no initiator must omit initiated_by (never null)")
			}
		})
	}
}

func TestInitiatedByOmitsTheLabelsTheCallerDidNotSupply(t *testing.T) {
	v, err := outbox.AppointmentFactData(agentFacts()["booked"], nil, &outbox.InitiatedBy{Via: "mcp"})
	stamp, _ := render(t, v, err)["initiated_by"].(map[string]any)
	if len(stamp) != 1 || stamp["via"] != "mcp" {
		t.Errorf("initiated_by = %v, want only via", stamp)
	}
}

// The yard policies (arrival, door, completion) are never agent-initiated, so
// their wire shape has no initiated_by even if a caller hands an initiator in.
func TestAPolicyFactNeverCarriesInitiatedBy(t *testing.T) {
	h := header(shared.Inbound)
	for name, e := range map[string]dockappointment.Event{
		"checked_in":      dockappointment.CheckedInEvent{Header: h, DoorCode: doorA, CheckedInAt: at(7)},
		"door_reassigned": dockappointment.DoorReassigned{Header: h, FromDoorCode: doorA, ToDoorCode: doorB},
		"completed":       dockappointment.CompletedEvent{Header: h, DoorCode: doorA, CompletedAt: at(9)},
	} {
		v, err := outbox.AppointmentFactData(e, nil, &outbox.InitiatedBy{Via: "mcp"})
		if _, present := render(t, v, err)["initiated_by"]; present {
			t.Errorf("%s must not carry initiated_by", name)
		}
	}
}
