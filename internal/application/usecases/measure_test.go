package usecases

import (
	"context"
	"errors"
	"fmt"
	"testing"

	"github.com/claudioed/dock-scheduling/internal/domain/dockappointment"
)

type commandRecorder struct{ got []string }

func (*commandRecorder) IgnoredFact(string) {}
func (*commandRecorder) ImplicitArrival()   {}
func (r *commandRecorder) AppointmentCommand(_ context.Context, action, outcome, reason string) {
	r.got = append(r.got, action+"/"+outcome+"/"+reason)
}

func TestCountCommandClassifiesTheOutcome(t *testing.T) {
	cases := map[string]error{
		"booked/accepted/none":               nil,
		"booked/rejected/door_double_booked": fmt.Errorf("wrap: %w", dockappointment.ErrDoorDoubleBooked),
		"booked/error/other":                 errors.New("anything else"),
	}
	for want, err := range cases {
		r := &commandRecorder{}
		New(Deps{Metrics: r}).countCommand(context.Background(), ActionBooked, err)
		if len(r.got) != 1 || r.got[0] != want {
			t.Errorf("countCommand(%v) = %v, want %s", err, r.got, want)
		}
	}
	New(Deps{}).countCommand(context.Background(), ActionBooked, nil) // no metrics port: no panic
}
