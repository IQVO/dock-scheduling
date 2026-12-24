package a2a

import (
	"encoding/json"
	"strings"
	"testing"

	"github.com/a2aproject/a2a-go/v2/a2a"
)

const testAgentURL = "http://dock-scheduling-a2a.warehouse-systems.svc.cluster.local:8093/"

func testCard() *a2a.AgentCard { return Card(Config{AgentURL: testAgentURL, Version: "1.0.0"}) }

func containsTag(tags []string, want string) bool {
	for _, tag := range tags {
		if tag == want {
			return true
		}
	}
	return false
}

// TestCardShape pins the identity, interface and capability surface of the
// Agent Card: the discovery contract other contexts program against.
func TestCardShape(t *testing.T) {
	card := testCard()
	if card.Name != "dock-scheduling" {
		t.Errorf("card name = %q, want dock-scheduling", card.Name)
	}
	if len(card.SupportedInterfaces) != 1 {
		t.Fatalf("card has %d interfaces, want 1", len(card.SupportedInterfaces))
	}
	iface := card.SupportedInterfaces[0]
	if iface.URL != testAgentURL || iface.ProtocolBinding != a2a.TransportProtocolJSONRPC {
		t.Errorf("interface = %+v, want JSONRPC at the configured agent URL", iface)
	}
	if card.Capabilities.Streaming {
		t.Error("streaming must not be advertised: this is a message-only agent")
	}
	if card.SecuritySchemes != nil {
		t.Error("card must declare no security schemes: the surface is unauthenticated fleet-wide")
	}
	if card.Provider == nil || card.Provider.Org != "IQVO" {
		t.Errorf("provider = %+v, want IQVO", card.Provider)
	}
}

// TestCardSkillsAreTheTwoContractSkills pins the surface of the wave-1
// contract: exactly two goal-shaped skills, appointment_options (L1) and
// book_or_reschedule_appointment (L3), each declaring its authority level.
func TestCardSkillsAreTheTwoContractSkills(t *testing.T) {
	want := map[string][]string{
		"appointment_options":            {"read", "authority:L1"},
		"book_or_reschedule_appointment": {"write", "authority:L3"},
	}
	card := testCard()
	if len(card.Skills) != len(want) {
		t.Fatalf("card has %d skills, want exactly %d (curated, goal-shaped)", len(card.Skills), len(want))
	}
	for _, s := range card.Skills {
		tags, known := want[s.ID]
		if !known {
			t.Errorf("unexpected skill %q on the card", s.ID)
			continue
		}
		for _, tag := range tags {
			if !containsTag(s.Tags, tag) {
				t.Errorf("skill %q must carry the tag %q, tags = %v", s.ID, tag, s.Tags)
			}
		}
		if s.Name == "" || s.Description == "" || len(s.Examples) == 0 {
			t.Errorf("skill %q lacks a name, description or example", s.ID)
		}
	}
}

// TestCardExamplesAreAcceptedByTheirOwnContract: the card never lies about
// its contract -- every example parses under the strict decoder, names its own
// skill and carries arguments the skill's own decoder and validators accept.
func TestCardExamplesAreAcceptedByTheirOwnContract(t *testing.T) {
	for _, s := range testCard().Skills {
		for _, ex := range s.Examples {
			var req skillRequest
			if err := decodeStrict([]byte(ex), &req); err != nil {
				t.Errorf("skill %q example is not valid under the strict decoder: %v", s.ID, err)
				continue
			}
			if req.Skill != s.ID {
				t.Errorf("skill %q example names skill %q", s.ID, req.Skill)
			}
			if prob := checkExample(req); prob != nil {
				t.Errorf("skill %q example is refused by its own contract: %s", s.ID, prob.summary())
			}
		}
	}
}

func checkExample(req skillRequest) *problem {
	switch req.Skill {
	case skillAppointmentOptions:
		_, prob := parseOptionsArgs(req.Arguments)
		return prob
	case skillBookOrReschedule:
		_, prob := parseWriteArgs(req.Arguments)
		return prob
	}
	return problemUnknownSkill(req.Skill)
}

// The card teaches the camelCase vocabulary only: the snake_case names of
// other surfaces, the deprecated key aliases and the write-only extras of the
// MCP surface that this agent does not take must never appear.
func TestCardOffersOnlyTheCanonicalVocabulary(t *testing.T) {
	raw, err := json.Marshal(testCard())
	if err != nil {
		t.Fatal(err)
	}
	for _, name := range []string{"window_start", "window_end", "door_code", "site_id", "asn_numbers", "idempotency_key", "buildingId", "siteCode", "Idempotency-Key"} {
		if strings.Contains(string(raw), name) {
			t.Errorf("the Agent Card mentions %q, a name this surface does not accept", name)
		}
	}
}

// The write skill is exactly book + reschedule: the card must not promise
// cancellation, ETA reports or carrier changes (the MCP surface has them; the
// two-skill A2A surface does not).
func TestCardDoesNotPromiseOtherWrites(t *testing.T) {
	for _, s := range testCard().Skills {
		if s.ID != skillBookOrReschedule {
			continue
		}
		text := strings.ToLower(s.Description + " " + s.Name)
		for _, forbidden := range []string{"cancel an", "report an eta", "register a carrier", "suspend"} {
			if strings.Contains(text, forbidden) {
				t.Errorf("the write skill description promises %q", forbidden)
			}
		}
		for _, must := range []string{"book", "reschedule", "idempotencykey", "human"} {
			if !strings.Contains(text, must) {
				t.Errorf("the write skill description must mention %q", must)
			}
		}
	}
}

func TestCardSerializable(t *testing.T) {
	raw, err := json.Marshal(testCard())
	if err != nil {
		t.Fatalf("marshal card: %v", err)
	}
	var back a2a.AgentCard
	if err := json.Unmarshal(raw, &back); err != nil {
		t.Fatalf("card JSON does not round-trip: %v", err)
	}
	if back.Name != "dock-scheduling" || len(back.Skills) != 2 {
		t.Errorf("round-tripped card = %q with %d skills", back.Name, len(back.Skills))
	}
}
