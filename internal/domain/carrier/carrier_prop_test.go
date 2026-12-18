package carrier_test

import (
	"errors"
	"regexp"
	"strings"
	"testing"
	"time"

	"pgregory.net/rapid"

	"github.com/claudioed/dock-scheduling/internal/domain/carrier"
)

var (
	propNow = time.Date(2026, 11, 5, 12, 0, 0, 0, time.UTC)
	mcCanon = regexp.MustCompile(`^(MC|MX)[0-9]{1,8}$`)
	digits  = regexp.MustCompile(`^[0-9]{1,8}$`)
)

// TestIdentityCanonicalFormProp: whatever NewIdentity accepts is in canonical form (name
// trimmed, usdot 1..8 digits, mc written MC<digits> or MX<digits>) and canonical form is a
// fixed point: building the identity again from its own accessors gives the same identity.
func TestIdentityCanonicalFormProp(t *testing.T) {
	rapid.Check(t, func(t *rapid.T) {
		name := rapid.SampledFrom([]string{"Acme", "  Acme  ", "", "   ", "bad\x00name"}).Draw(t, "name")
		usdot := rapid.SampledFrom([]string{"", "  ", "0", "12345678", "123456789", " 42 ", "4 2", "abc"}).Draw(t, "usdot")
		mc := rapid.SampledFrom([]string{"", "  ", "12", "mc12", "MX 7", "MC-8", "MC", "MQ1", "123456789", " mx00012 "}).Draw(t, "mc")
		id, err := carrier.NewIdentity(name, usdot, mc)
		if err != nil {
			return
		}
		if id.Name() == "" || id.Name() != strings.TrimSpace(id.Name()) {
			t.Fatalf("name %q is not trimmed and non-empty", id.Name())
		}
		if id.USDOT() != "" && !digits.MatchString(id.USDOT()) {
			t.Fatalf("usdot %q is not 1..8 digits", id.USDOT())
		}
		if id.MC() != "" && !mcCanon.MatchString(id.MC()) {
			t.Fatalf("mc %q is not canonical", id.MC())
		}
		again, err := carrier.NewIdentity(id.Name(), id.USDOT(), id.MC())
		if err != nil || again != id {
			t.Fatalf("canonical identity %+v is not a fixed point: %+v, %v", id, again, err)
		}
	})
}

// carrierModel is the oracle of the suspend/reinstate lifecycle.
type carrierModel struct {
	c         *carrier.Carrier
	version   int64
	suspended bool
	step      int
}

func (m *carrierModel) now() time.Time {
	m.step++
	return propNow.Add(time.Duration(m.step) * time.Minute)
}

func (m *carrierModel) suspend(t *rapid.T) {
	reason := rapid.SampledFrom([]string{"unpaid", "", "  ", "bad\x07"}).Draw(t, "reason")
	evs, err := m.c.Suspend(reason, m.now())
	switch {
	case reason != "unpaid":
		if !errors.Is(err, carrier.ErrInvalidSuspensionReason) {
			t.Fatalf("suspend(%q): %v", reason, err)
		}
	case m.suspended:
		if !errors.Is(err, carrier.ErrCarrierAlreadySuspended) {
			t.Fatalf("suspend twice: %v", err)
		}
	default:
		if err != nil || len(evs) != 1 {
			t.Fatalf("suspend: %v %v", evs, err)
		}
		m.version, m.suspended = m.version+1, true
	}
}

func (m *carrierModel) reinstate(t *rapid.T) {
	evs, err := m.c.Reinstate(m.now())
	if !m.suspended {
		if !errors.Is(err, carrier.ErrCarrierNotSuspended) {
			t.Fatalf("reinstate an active carrier: %v", err)
		}
		return
	}
	if err != nil || len(evs) != 1 {
		t.Fatalf("reinstate: %v %v", evs, err)
	}
	m.version, m.suspended = m.version+1, false
}

func (m *carrierModel) check(t *rapid.T) {
	c := m.c
	if c.Version() != m.version || (c.Status() == carrier.Suspended) != m.suspended {
		t.Fatalf("carrier v%d %s, model v%d suspended=%v", c.Version(), c.Status(), m.version, m.suspended)
	}
	if hasRecord := c.SuspensionReason() != "" && !c.SuspendedAt().IsZero(); hasRecord != m.suspended || (!m.suspended && (c.SuspensionReason() != "" || !c.SuspendedAt().IsZero())) {
		t.Fatalf("reason %q / suspendedAt %v do not match suspended=%v", c.SuspensionReason(), c.SuspendedAt(), m.suspended)
	}
	if err := c.CheckCanBook(); m.suspended != errors.Is(err, carrier.ErrCarrierSuspended) || (!m.suspended && err != nil) {
		t.Fatalf("CheckCanBook = %v while suspended=%v", err, m.suspended)
	}
}

// TestCarrierSuspendReinstateProp: a random sequence of suspend and reinstate keeps the
// invariants: version +1 per accepted change only, ACTIVE has no reason and a zero suspension
// time, SUSPENDED has both, and CheckCanBook refuses exactly while suspended.
func TestCarrierSuspendReinstateProp(t *testing.T) {
	rapid.Check(t, func(t *rapid.T) {
		c, evs, err := carrier.Register("ACMF", "Acme", "", "", propNow)
		if err != nil || len(evs) != 1 {
			t.Fatalf("register: %v %v", evs, err)
		}
		m := &carrierModel{c: c, version: 1}
		actions := []func(*rapid.T){m.suspend, m.reinstate}
		for i, n := 0, rapid.IntRange(3, 40).Draw(t, "steps"); i < n; i++ { // t.Repeat stops after a handful of steps
			rapid.SampledFrom(actions).Draw(t, "action")(t)
			m.check(t)
		}
	})
}
