package dockplan_test

import (
	"testing"
	"time"

	"github.com/claudioed/dock-scheduling/internal/domain/dockplan"
)

func TestThePolicyIsOffUnlessTheSiteSetAGrace(t *testing.T) {
	if (dockplan.Policy{}).Enabled() || (dockplan.Policy{NoShowAfter: time.Hour}).Enabled() {
		t.Fatal("no grace, no policy")
	}
	if !(dockplan.Policy{Grace: time.Minute}).Enabled() {
		t.Fatal("a grace of one minute opts in")
	}
	if got := (dockplan.Policy{}).Classify(hm(8, 0), hm(23, 0)); got != dockplan.NotLate {
		t.Fatalf("an OFF policy proposes nothing, however late: %s", got)
	}
}

func TestClassifyFollowsTheWindowStartTheGraceAndTheNoShowInstant(t *testing.T) {
	start := hm(8, 0)
	p := dockplan.Policy{Grace: 30 * time.Minute, NoShowAfter: 90 * time.Minute}
	for _, c := range []struct {
		at   time.Time
		want dockplan.Verdict
	}{
		{hm(7, 0), dockplan.NotLate},
		{hm(8, 0), dockplan.NotLate},  // the window starts now: not late yet
		{hm(8, 1), dockplan.InGrace},  // one minute late
		{hm(8, 30), dockplan.InGrace}, // the last minute of the grace
		{hm(8, 31), dockplan.Waiting},
		{hm(9, 29), dockplan.Waiting},
		{hm(9, 30), dockplan.NoShow}, // the no-show instant itself
		{hm(14, 0), dockplan.NoShow},
	} {
		if got := p.Classify(start, c.at); got != c.want {
			t.Errorf("at %s: %s, want %s", c.at.Format("15:04"), got, c.want)
		}
	}
}

func TestWithoutANoShowInstantTheNoShowComesRightAfterTheGrace(t *testing.T) {
	p := dockplan.Policy{Grace: 30 * time.Minute}
	if got := p.NoShowAt(hm(8, 0)); !got.Equal(hm(8, 30)) {
		t.Fatalf("no-show at %s", got)
	}
	if got := p.Classify(hm(8, 0), hm(8, 31)); got != dockplan.NoShow {
		t.Fatalf("one minute past the grace: %s", got)
	}
	// A no-show instant before the grace is lifted to the grace.
	odd := dockplan.Policy{Grace: 30 * time.Minute, NoShowAfter: 10 * time.Minute}
	if got := odd.NoShowAt(hm(8, 0)); !got.Equal(hm(8, 30)) {
		t.Fatalf("no-show at %s", got)
	}
	if got := (dockplan.Policy{Grace: 30 * time.Minute, NoShowAfter: 45 * time.Minute}).NoShowAt(hm(8, 0)); !got.Equal(hm(8, 45)) {
		t.Fatalf("no-show at %s", got)
	}
}
