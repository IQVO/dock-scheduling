package http

import (
	"errors"
	"net/http/httptest"
	"net/url"
	"strconv"
	"strings"
	"testing"
	"time"

	"pgregory.net/rapid"
)

// TestIdempotencyKeyShapeProp: a key is valid exactly when it is 1..128 bytes of printable
// ASCII (0x20..0x7e): an empty key, an over-long one, a control character or any non-ASCII
// byte makes it invalid.
func TestIdempotencyKeyShapeProp(t *testing.T) {
	rapid.Check(t, func(t *rapid.T) {
		key := string(rapid.SliceOfN(rapid.SampledFrom([]byte("aZ09-_~ !\x00\x1f\x7f\x80\xc3\xff")), 0, 140).Draw(t, "key"))
		want := len(key) >= 1 && len(key) <= 128
		for i := 0; i < len(key); i++ {
			want = want && key[i] >= 0x20 && key[i] <= 0x7e
		}
		if got := validIdempotencyKey(key); got != want {
			t.Fatalf("validIdempotencyKey(%q) = %v, want %v", key, got, want)
		}
	})
}

// TestETagRoundTripProp: the ETag the service writes is read back by If-Match as the same
// version, weak or strong; "*" and absence mean no precondition (0); zero, negative and
// non-numeric tags are refused as invalid If-Match.
func TestETagRoundTripProp(t *testing.T) {
	rapid.Check(t, func(t *rapid.T) {
		v := rapid.Int64Range(1, 1<<62).Draw(t, "version")
		r := httptest.NewRequest("GET", "/", nil)
		r.Header.Set("If-Match", etag(v))
		if got, err := ifMatchVersion(r); err != nil || got != v {
			t.Fatalf("If-Match %q read as %d, %v; want %d", etag(v), got, err, v)
		}
		r.Header.Set("If-Match", strings.TrimPrefix(etag(v), "W/"))
		if got, err := ifMatchVersion(r); err != nil || got != v {
			t.Fatalf("strong If-Match read as %d, %v; want %d", got, err, v)
		}
		for _, none := range []string{"", "*", "  "} {
			r.Header.Set("If-Match", none)
			if got, err := ifMatchVersion(r); err != nil || got != 0 {
				t.Fatalf("If-Match %q = %d, %v; want no precondition", none, got, err)
			}
		}
		bad := rapid.SampledFrom([]string{`W/"0"`, `"-3"`, `W/"abc"`, `W/""`, "1.5", strconv.FormatInt(-v, 10)}).Draw(t, "bad")
		r.Header.Set("If-Match", bad)
		if _, err := ifMatchVersion(r); !errors.Is(err, errInvalidIfMatch) {
			t.Fatalf("If-Match %q: %v, want invalid", bad, err)
		}
	})
}

// TestQueryTimeProp: an RFC 3339 query value is returned as its UTC instant; an absent one
// is the zero time; a repeated one and a non-time are refused as invalid query.
func TestQueryTimeProp(t *testing.T) {
	rapid.Check(t, func(t *rapid.T) {
		at := time.Unix(rapid.Int64Range(86_400, 253_402_300_799-86_400).Draw(t, "unix"), 0).UTC()
		zone := time.FixedZone("z", rapid.IntRange(-14, 14).Draw(t, "zoneH")*3600)
		q := url.Values{"from": {at.In(zone).Format(time.RFC3339)}}
		got, err := queryTime(httptest.NewRequest("GET", "/?"+q.Encode(), nil), "from")
		if err != nil || !got.Equal(at) || got.Location() != time.UTC {
			t.Fatalf("queryTime(%v) = %v, %v; want %v", q, got, err, at)
		}
		if zero, err := queryTime(httptest.NewRequest("GET", "/", nil), "from"); err != nil || !zero.IsZero() {
			t.Fatalf("absent time = %v, %v", zero, err)
		}
		q.Add("from", q.Get("from"))
		if _, err := queryTime(httptest.NewRequest("GET", "/?"+q.Encode(), nil), "from"); !errors.Is(err, errInvalidQuery) {
			t.Fatalf("repeated time accepted: %v", err)
		}
	})
}
