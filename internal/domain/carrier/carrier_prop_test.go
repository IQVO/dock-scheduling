package carrier_test

import (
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
