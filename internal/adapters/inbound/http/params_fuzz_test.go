package http

import (
	"errors"
	"net/http"
	"net/http/httptest"
	"strconv"
	"strings"
	"testing"
	"time"
)

func checkQueryParsers(t *testing.T, r *http.Request) {
	t.Helper()
	got, err := queryTime(r, "from")
	if err != nil && !errors.Is(err, errInvalidQuery) {
		t.Fatalf("queryTime(%q): untyped refusal %v", r.URL.RawQuery, err)
	}
	if err == nil && !got.IsZero() && got.Location() != time.UTC {
		t.Fatalf("queryTime(%q) = %v is not UTC", r.URL.RawQuery, got)
	}
	if _, err := queryBool(r, "flag"); err != nil && !errors.Is(err, errInvalidQuery) {
		t.Fatalf("queryBool(%q): untyped refusal %v", r.URL.RawQuery, err)
	}
}

func checkIfMatch(t *testing.T, r *http.Request) {
	t.Helper()
	v, err := ifMatchVersion(r)
	if err != nil {
		if !errors.Is(err, errInvalidIfMatch) {
			t.Fatalf("ifMatchVersion(%q): untyped refusal %v", r.Header.Get("If-Match"), err)
		}
		return
	}
	if v < 0 || (v > 0 && !strings.Contains(r.Header.Get("If-Match"), strconv.FormatInt(v, 10))) {
		t.Fatalf("ifMatchVersion(%q) = %d", r.Header.Get("If-Match"), v)
	}
}

// FuzzQueryAndIfMatchParsers: any raw query string and If-Match header never panic the
// parsers; every refusal is the parser's typed error; an accepted time is UTC, an accepted
// If-Match is 0 (no precondition) or a positive version that appears in the header.
func FuzzQueryAndIfMatchParsers(f *testing.F) {
	f.Add("from=2026-11-06T08:00:00Z&flag=true", `W/"3"`)
	f.Add("from=x&from=y&flag=maybe", "*")
	f.Add("from=%zz", `"0"`)
	f.Add("", "")
	f.Fuzz(func(t *testing.T, rawQuery, ifMatch string) {
		if strings.ContainsAny(rawQuery, " \r\n\x00") || strings.ContainsAny(ifMatch, "\r\n\x00") {
			t.Skip() // not representable in a request line / header
		}
		r := httptest.NewRequest("GET", "/", nil)
		r.URL.RawQuery = rawQuery
		r.Header.Set("If-Match", ifMatch)
		checkQueryParsers(t, r)
		checkIfMatch(t, r)
	})
}
