package shared_test

import (
	"errors"
	"strings"
	"testing"
	"unicode"
	"unicode/utf8"

	"pgregory.net/rapid"

	"github.com/claudioed/dock-scheduling/internal/domain/shared"
)

// glnCheckDigit is an independent GS1 implementation: weight 3 on the rightmost data digit,
// then 1, 3, 1 ... moving left; the check digit tops the sum up to a multiple of ten.
func glnCheckDigit(data []int) int {
	sum := 0
	for i := len(data) - 1; i >= 0; i-- {
		w := 1
		if (len(data)-1-i)%2 == 0 {
			w = 3
		}
		sum += data[i] * w
	}
	return (10 - sum%10) % 10
}

func digitsString(ds []int) string {
	var b strings.Builder
	for _, d := range ds {
		b.WriteByte(byte('0' + d))
	}
	return b.String()
}

// TestGLNCheckDigitProp: a 13 digit string with the right GS1 check digit is accepted and
// returned verbatim; changing any single digit, or the length, or one character to a
// non-digit, is refused (the mod-10 check detects every single-digit error).
func TestGLNCheckDigitProp(t *testing.T) {
	rapid.Check(t, func(t *rapid.T) {
		data := rapid.SliceOfN(rapid.IntRange(0, 9), 12, 12).Draw(t, "data")
		valid := digitsString(append(append([]int(nil), data...), glnCheckDigit(data)))
		got, err := shared.NewGLN(valid)
		if err != nil || got.String() != valid {
			t.Fatalf("NewGLN(%q) = %q, %v", valid, got, err)
		}
		pos := rapid.IntRange(0, 12).Draw(t, "pos")
		delta := rapid.IntRange(1, 9).Draw(t, "delta")
		b := []byte(valid)
		b[pos] = byte('0' + (int(b[pos]-'0')+delta)%10)
		if _, err := shared.NewGLN(string(b)); !errors.Is(err, shared.ErrInvalidGLN) {
			t.Fatalf("NewGLN(%q) accepted a one-digit corruption of %q", b, valid)
		}
		b = []byte(valid)
		b[pos] = rapid.SampledFrom([]byte{'x', ' ', '-', 0xff}).Draw(t, "junk")
		if _, err := shared.NewGLN(string(b)); !errors.Is(err, shared.ErrInvalidGLN) {
			t.Fatalf("NewGLN(%q) accepted a non-digit", b)
		}
		for _, bad := range []string{valid[:12], valid + "0", ""} {
			if _, err := shared.NewGLN(bad); !errors.Is(err, shared.ErrInvalidGLN) {
				t.Fatalf("NewGLN(%q) accepted a wrong length", bad)
			}
		}
	})
}

func tokenOK(s string, max int) bool {
	if s == "" || utf8.RuneCountInString(s) > max {
		return false
	}
	return strings.IndexFunc(s, func(r rune) bool { return r == '/' || unicode.IsSpace(r) || unicode.IsControl(r) }) < 0
}

// TestDoorCodeAndSiteIDProp: both accept exactly 1..64 characters without whitespace,
// control characters or '/', and an accepted value reads back unchanged.
func TestDoorCodeAndSiteIDProp(t *testing.T) {
	alphabet := []rune("abZ09-_.# /\t\n\u00a0\u0000é世")
	rapid.Check(t, func(t *rapid.T) {
		s := string(rapid.SliceOfN(rapid.SampledFrom(alphabet), 0, 70).Draw(t, "runes"))
		door, doorErr := shared.NewDoorCode(s)
		site, siteErr := shared.NewSiteID(s)
		want := tokenOK(s, 64)
		if (doorErr == nil) != want || (siteErr == nil) != want {
			t.Fatalf("%q: door err %v, site err %v, want accepted=%v", s, doorErr, siteErr, want)
		}
		if want && (door.String() != s || site.String() != s) {
			t.Fatalf("%q read back as door %q site %q", s, door, site)
		}
		if !want && (!errors.Is(doorErr, shared.ErrInvalidDoorCode) || !errors.Is(siteErr, shared.ErrInvalidSiteID)) {
			t.Fatalf("%q: refusals %v, %v are not the typed errors", s, doorErr, siteErr)
		}
	})
}

// TestCarrierValueObjectProp: a carrier needs a non-blank name of at most 100 characters
// without control characters, and a SCAC of 2..4 upper-case letters (or none).
func TestCarrierValueObjectProp(t *testing.T) {
	rapid.Check(t, func(t *rapid.T) {
		name := string(rapid.SliceOfN(rapid.SampledFrom([]rune("Acme \t\u0007x")), 0, 105).Draw(t, "name"))
		scac := rapid.SampledFrom([]string{"", "A", "AB", "ABCD", "ABCDE", "abc", "A1B", "ÀB"}).Draw(t, "scac")
		c, err := shared.NewCarrier(name, scac)
		wantName := strings.TrimSpace(name) != "" && utf8.RuneCountInString(name) <= 100 && strings.IndexFunc(name, unicode.IsControl) < 0
		wantSCAC := scac == "" || (len(scac) >= 2 && len(scac) <= 4 && strings.Trim(scac, "ABCDEFGHIJKLMNOPQRSTUVWXYZ") == "")
		if (err == nil) != (wantName && wantSCAC) {
			t.Fatalf("NewCarrier(%q, %q) err=%v, want ok=%v", name, scac, err, wantName && wantSCAC)
		}
		if err == nil && (c.Name() != name || c.SCAC() != scac) {
			t.Fatalf("carrier %q/%q read back as %q/%q", name, scac, c.Name(), c.SCAC())
		}
	})
}

// TestEnumsRoundTripProp: every direction and dock flow parses back to itself, anything
// else is refused with the typed error, and a flow allows exactly the directions it names.
func TestEnumsRoundTripProp(t *testing.T) {
	rapid.Check(t, func(t *rapid.T) {
		d := rapid.SampledFrom([]shared.Direction{shared.Inbound, shared.Outbound}).Draw(t, "direction")
		f := rapid.SampledFrom([]shared.DockFlow{shared.FlowInbound, shared.FlowOutbound, shared.FlowBoth}).Draw(t, "flow")
		if got, err := shared.ParseDirection(string(d)); err != nil || got != d {
			t.Fatalf("ParseDirection(%q) = %q, %v", d, got, err)
		}
		if got, err := shared.ParseDockFlow(string(f)); err != nil || got != f {
			t.Fatalf("ParseDockFlow(%q) = %q, %v", f, got, err)
		}
		want := f == shared.FlowBoth || (f == shared.FlowInbound) == (d == shared.Inbound)
		if f.Allows(d) != want {
			t.Fatalf("%s.Allows(%s) = %v, want %v", f, d, f.Allows(d), want)
		}
	})
}

// TestEnumsRefuseEverythingElseProp: only the exact spellings parse, and an unknown dock
// flow allows no direction.
func TestEnumsRefuseEverythingElseProp(t *testing.T) {
	rapid.Check(t, func(t *rapid.T) {
		junk := rapid.OneOf(rapid.String(), rapid.SampledFrom([]string{"inbound", "INBOUND ", "both", "BOTH", "Out", ""})).Draw(t, "junk")
		_, dirErr := shared.ParseDirection(junk)
		if (dirErr == nil) != (junk == "INBOUND" || junk == "OUTBOUND") {
			t.Fatalf("ParseDirection(%q) err=%v", junk, dirErr)
		}
		_, flowErr := shared.ParseDockFlow(junk)
		known := junk == "Inbound" || junk == "Outbound" || junk == "Both"
		if (flowErr == nil) != known {
			t.Fatalf("ParseDockFlow(%q) err=%v", junk, flowErr)
		}
		if !known && (shared.DockFlow(junk).Allows(shared.Inbound) || shared.DockFlow(junk).Allows(shared.Outbound)) {
			t.Fatalf("unknown flow %q allows a direction", junk)
		}
	})
}
