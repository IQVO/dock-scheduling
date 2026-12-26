package a2a

import "testing"

// A client chooses the skill id, so an unknown one never names a span.
func TestSpanSkillNeverCarriesAClientChosenID(t *testing.T) {
	for _, id := range []string{skillAppointmentOptions, skillBookOrReschedule} {
		if got := spanSkill(id); got != id {
			t.Errorf("spanSkill(%q) = %q", id, got)
		}
	}
	if got := spanSkill("x\nforged"); got != "unknown" {
		t.Errorf("spanSkill(unknown) = %q", got)
	}
}
