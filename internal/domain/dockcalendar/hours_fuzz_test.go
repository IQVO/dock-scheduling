package dockcalendar_test

import (
	"errors"
	"testing"

	dc "github.com/claudioed/dock-scheduling/internal/domain/dockcalendar"
)

// FuzzNewOperatingHours: no panic on any input; a refusal is ErrInvalidOperatingHours; an
// accepted row reads back through its accessors and rebuilds to the same row, and always
// opens strictly before it closes.
func FuzzNewOperatingHours(f *testing.F) {
	f.Add("D1", "MON", "08:00", "17:30", "America/Sao_Paulo")
	f.Add("", "SUN", "00:00", "24:00", "UTC")
	f.Add("D1", "MON", "24:00", "24:00", "Local")
	f.Add("a b", "XXX", "+1:00", "-1:00", "")
	f.Add("D1", "FRI", "09:60", "10:00", "Europe/../etc")
	f.Fuzz(func(t *testing.T, door, weekday, opens, closes, tz string) {
		row, err := dc.NewOperatingHours(door, dc.Weekday(weekday), opens, closes, tz)
		if err != nil {
			if !errors.Is(err, dc.ErrInvalidOperatingHours) {
				t.Fatalf("untyped refusal %v", err)
			}
			return
		}
		if row.OpensAt() >= row.ClosesAt() {
			t.Fatalf("row opens at %s, closes at %s", row.OpensAt(), row.ClosesAt())
		}
		again, err := dc.NewOperatingHours(string(row.DoorCode()), row.Weekday(), row.OpensAt(), row.ClosesAt(), row.Timezone())
		if err != nil || again.OpensAt() != row.OpensAt() || again.ClosesAt() != row.ClosesAt() || again.Weekday() != row.Weekday() || again.DoorCode() != row.DoorCode() {
			t.Fatalf("row %s-%s does not rebuild: %v", row.OpensAt(), row.ClosesAt(), err)
		}
	})
}
