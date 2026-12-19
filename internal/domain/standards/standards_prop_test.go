package standards_test

import (
	"testing"

	"pgregory.net/rapid"

	"github.com/claudioed/dock-scheduling/internal/domain/shared"
	"github.com/claudioed/dock-scheduling/internal/domain/standards"
)

// TestOfIsTotalAndHonestProp: for any event name and direction, Of knows the event exactly
// when the table decides it (Events lists each decided event once); an unknown event has no
// standard field; a known one only ever carries a code from the published code lists (X12
// AA/AB/X1/X3, CBV arriving) or nothing, never an invented value.
func TestOfIsTotalAndHonestProp(t *testing.T) {
	events := standards.Events()
	decided := map[string]bool{}
	for _, e := range events {
		if decided[e] {
			t.Fatalf("Events lists %s twice", e)
		}
		decided[e] = true
	}
	x12 := map[string]bool{"": true, standards.X12PickUpAppointment: true, standards.X12DeliveryAppointment: true, standards.X12ArrivedAtPickUp: true, standards.X12ArrivedAtDelivery: true}
	rapid.Check(t, func(t *rapid.T) {
		event := rapid.OneOf(rapid.SampledFrom(events), rapid.String(), rapid.SampledFrom([]string{"", "DockAppointmentBooked ", "dockappointmentbooked"})).Draw(t, "event")
		dir := rapid.SampledFrom([]shared.Direction{shared.Inbound, shared.Outbound, "", "SIDEWAYS"}).Draw(t, "direction")
		s, known := standards.Of(event, dir)
		if known != decided[event] {
			t.Fatalf("Of(%q, %q) known=%v, but the table decides it: %v", event, dir, known, decided[event])
		}
		if !known && s != (standards.Semantics{}) {
			t.Fatalf("an unknown event %q carries %+v", event, s)
		}
		if !x12[s.X12Status] || (s.CBVBizStep != "" && s.CBVBizStep != standards.CBVArriving) {
			t.Fatalf("Of(%q, %q) = %+v is outside the published code lists", event, dir, s)
		}
	})
}
