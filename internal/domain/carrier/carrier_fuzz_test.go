package carrier_test

import (
	"errors"
	"testing"

	"github.com/claudioed/dock-scheduling/internal/domain/carrier"
)

// FuzzNewIdentity: no panic on any text; a refusal is one of the identity's typed errors; an
// accepted identity is a fixed point of its own accessors.
func FuzzNewIdentity(f *testing.F) {
	f.Add("Acme", "123", "MC456")
	f.Add("", "", "")
	f.Add("  x ", " 12345678 ", " mx 9 ")
	f.Add("n\x00", "٣", "MC\xff")
	f.Fuzz(func(t *testing.T, name, usdot, mc string) {
		id, err := carrier.NewIdentity(name, usdot, mc)
		if err != nil {
			if !errors.Is(err, carrier.ErrInvalidCarrierName) && !errors.Is(err, carrier.ErrInvalidUSDOT) && !errors.Is(err, carrier.ErrInvalidMC) {
				t.Fatalf("NewIdentity(%q,%q,%q): untyped refusal %v", name, usdot, mc, err)
			}
			return
		}
		again, err := carrier.NewIdentity(id.Name(), id.USDOT(), id.MC())
		if err != nil || again != id {
			t.Fatalf("identity %+v is not a fixed point: %+v, %v", id, again, err)
		}
	})
}

// FuzzNewScacAndStatus: SCAC and status parsers never panic and accepted values read back verbatim.
func FuzzNewScacAndStatus(f *testing.F) {
	for _, s := range []string{"", "AB", "ABCDE", "ab", "ACTIVE", "SUSPENDED", "\xff"} {
		f.Add(s)
	}
	f.Fuzz(func(t *testing.T, s string) {
		if v, err := carrier.NewScac(s); err == nil && v.String() != s || err != nil && !errors.Is(err, carrier.ErrInvalidScac) {
			t.Fatalf("NewScac(%q) = %q, %v", s, v, err)
		}
		if v, err := carrier.ParseStatus(s); err == nil && string(v) != s || err != nil && !errors.Is(err, carrier.ErrInvalidStatus) {
			t.Fatalf("ParseStatus(%q) = %q, %v", s, v, err)
		}
	})
}
