package shared_test

import (
	"errors"
	"testing"

	"github.com/claudioed/dock-scheduling/internal/domain/shared"
)

// tokenParsers are the string parsers that return a typed value read back verbatim.
var tokenParsers = []struct {
	name string
	typ  error
	// parse returns the accepted value as text.
	parse func(string) (string, error)
}{
	{"NewDoorCode", shared.ErrInvalidDoorCode, func(s string) (string, error) { v, err := shared.NewDoorCode(s); return v.String(), err }},
	{"NewSiteID", shared.ErrInvalidSiteID, func(s string) (string, error) { v, err := shared.NewSiteID(s); return v.String(), err }},
	{"ParseDirection", shared.ErrInvalidDirection, func(s string) (string, error) { v, err := shared.ParseDirection(s); return string(v), err }},
	{"ParseDockFlow", shared.ErrInvalidDockFlow, func(s string) (string, error) { v, err := shared.ParseDockFlow(s); return string(v), err }},
	{"NewGLN", shared.ErrInvalidGLN, func(s string) (string, error) { v, err := shared.NewGLN(s); return v.String(), err }},
}

// FuzzValueObjectParsers: no parser panics on any string, an accepted value reads back
// unchanged, and a refusal is always the parser's own typed error.
func FuzzValueObjectParsers(f *testing.F) {
	for _, s := range []string{"", "WH1-DOCK-D01", "a b", "a/b", "INBOUND", "Both", "4006381333931", "4006381333932", "ACME\x00", "\xff\xfe"} {
		f.Add(s, s)
	}
	f.Fuzz(func(t *testing.T, a, b string) {
		for _, p := range tokenParsers {
			got, err := p.parse(a)
			if err != nil && !errors.Is(err, p.typ) || err == nil && got != a {
				t.Fatalf("%s(%q) = %q, %v", p.name, a, got, err)
			}
		}
		c, err := shared.NewCarrier(a, b)
		if err != nil && !errors.Is(err, shared.ErrInvalidCarrier) || err == nil && (c.Name() != a || c.SCAC() != b) {
			t.Fatalf("NewCarrier(%q, %q) = %+v, %v", a, b, c, err)
		}
	})
}
