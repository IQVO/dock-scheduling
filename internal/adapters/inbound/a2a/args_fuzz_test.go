package a2a

import (
	"encoding/json"
	"errors"
	"net/http"
	"testing"
	"time"

	"pgregory.net/rapid"
)

// checkBookArgs asserts the accepted book arguments belong to the book operation and build a
// UTC command or a typed refusal.
func checkBookArgs(t *testing.T, head string, args *bookArgs) {
	t.Helper()
	if head != operationBook || args.Operation != operationBook {
		t.Fatalf("book arguments accepted for operation %q", head)
	}
	cmd, err := args.command()
	if err != nil {
		if !errors.Is(err, errInvalidArgument) {
			t.Fatalf("book command refused with an untyped error: %v", err)
		}
		return
	}
	if cmd.WindowStart.Location() != time.UTC || cmd.WindowEnd.Location() != time.UTC {
		t.Fatalf("book command times are not UTC: %+v", cmd)
	}
}

// checkRescheduleArgs is checkBookArgs for the reschedule operation.
func checkRescheduleArgs(t *testing.T, head string, args *rescheduleArgs) {
	t.Helper()
	if head != operationReschedule || args.Operation != operationReschedule {
		t.Fatalf("reschedule arguments accepted for operation %q", head)
	}
	cmd, err := args.command()
	if err != nil {
		if !errors.Is(err, errInvalidArgument) {
			t.Fatalf("reschedule command refused with an untyped error: %v", err)
		}
		return
	}
	if cmd.ExpectedVersion < 0 || cmd.AppointmentID == "" || cmd.WindowStart.Location() != time.UTC {
		t.Fatalf("reschedule command breaks its own checks: %+v", cmd)
	}
}

// FuzzParseWriteArgs: any bytes as the write skill's arguments never panic and are either
// accepted as exactly ONE operation's arguments (named by the document itself) or refused as
// a 400 invalid-argument problem, never a 5xx. An accepted book or reschedule builds a
// command or refuses it as an invalid argument; accepted timestamps come back in UTC.
func FuzzParseWriteArgs(f *testing.F) {
	for _, s := range []string{
		``, `{}`, `{"operation":"book"}`, `{"operation":"reschedule","appointmentId":"appt-1"}`,
		`{"operation":"book","doorCode":"D1","direction":"INBOUND","carrier":"ACME","windowStart":"2026-11-06T08:00:00Z","windowEnd":"2026-11-06T09:00:00Z","asnNumbers":["A1"],"idempotencyKey":"k"}`,
		`{"operation":"reschedule","appointmentId":"appt-1","windowStart":"2026-11-06T08:00:00-03:00","windowEnd":"2026-11-06T09:00:00-03:00","expectedVersion":-1}`,
		`{"operation":"book","appointmentId":"x"}`, `{"operation":"cancel"}`, `{"operation":"book"}}`, `[1]`, `null`,
	} {
		f.Add([]byte(s))
	}
	f.Fuzz(func(t *testing.T, raw []byte) {
		args, prob := parseWriteArgs(raw)
		if prob != nil {
			if prob.Status != http.StatusBadRequest {
				t.Fatalf("parseWriteArgs(%q) answered status %d: %+v", raw, prob.Status, prob)
			}
			return
		}
		var head struct{ Operation string }
		if err := json.Unmarshal(raw, &head); err != nil {
			t.Fatalf("accepted arguments that are not a JSON object: %q", raw)
		}
		switch {
		case args.book != nil && args.reschedule == nil:
			checkBookArgs(t, head.Operation, args.book)
		case args.reschedule != nil && args.book == nil:
			checkRescheduleArgs(t, head.Operation, args.reschedule)
		default:
			t.Fatalf("parseWriteArgs(%q) accepted neither or both operations: %+v", raw, args)
		}
	})
}

// FuzzParseOptionsArgs: any bytes as appointment_options arguments never panic and are
// accepted or refused as a 400; an accepted request has its four required values, UTC
// bounds, 0..240 minutes and at most 10 non-blank door codes.
func FuzzParseOptionsArgs(f *testing.F) {
	for _, s := range []string{
		``, `{}`,
		`{"siteId":"WH1","direction":"INBOUND","windowStart":"2026-11-06T08:00:00Z","windowEnd":"2026-11-06T18:00:00Z"}`,
		`{"siteId":"WH1","direction":"OUTBOUND","windowStart":"2026-11-06T08:00:00Z","windowEnd":"2026-11-06T18:00:00Z","doorCodes":["D1"],"minutes":241}`,
		`{"siteId":"WH1","direction":"INBOUND","windowStart":"2026-11-06T08:00:00Z","windowEnd":"2026-11-06T18:00:00Z","doorCodes":["D1",""]}`,
		`{"siteId":"WH1","direction":"INBOUND","windowStart":"x","windowEnd":"y","minutes":-1}`, `{"site_id":"WH1"}`, `{}{}`,
	} {
		f.Add([]byte(s))
	}
	f.Fuzz(func(t *testing.T, raw []byte) {
		req, prob := parseOptionsArgs(raw)
		if prob != nil {
			if prob.Status != http.StatusBadRequest {
				t.Fatalf("parseOptionsArgs(%q) answered status %d: %+v", raw, prob.Status, prob)
			}
			return
		}
		if req.siteID == "" || req.direction == "" || req.minutes < 0 || req.minutes > maxMinutes || len(req.doors) > maxDoors ||
			req.start.Location() != time.UTC || req.end.Location() != time.UTC {
			t.Fatalf("accepted request breaks the argument rules: %+v", req)
		}
		for _, d := range req.doors {
			if d == "" {
				t.Fatalf("accepted a blank door code: %+v", req)
			}
		}
	})
}

// FuzzParseTimestamp: any text never panics; an accepted value is the same instant as the
// RFC 3339 reading of the text, in UTC; a refusal is a typed invalid argument; blank is refused.
func FuzzParseTimestamp(f *testing.F) {
	for _, s := range []string{"", " ", "2026-11-06T08:00:00Z", "2026-11-06T08:00:00.123456789+05:30", "2026-11-06", "2026-13-40T25:61:61Z", "0000-01-01T00:00:00Z"} {
		f.Add(s)
	}
	f.Fuzz(func(t *testing.T, s string) {
		got, err := parseTimestamp("windowStart", s)
		if err != nil {
			if !errors.Is(err, errInvalidArgument) {
				t.Fatalf("parseTimestamp(%q): untyped refusal %v", s, err)
			}
			return
		}
		want, perr := time.Parse(time.RFC3339, s)
		if perr != nil || !got.Equal(want) || got.Location() != time.UTC {
			t.Fatalf("parseTimestamp(%q) = %v, want %v (%v) in UTC", s, got, want, perr)
		}
	})
}

// TestTimestampRoundTripProp: every instant written in RFC 3339 in any zone parses back to
// the same UTC instant.
func TestTimestampRoundTripProp(t *testing.T) {
	rapid.Check(t, func(t *rapid.T) {
		at := time.Unix(rapid.Int64Range(86_400, 253_402_300_799-86_400).Draw(t, "unix"), int64(rapid.IntRange(0, 999_999_999).Draw(t, "nanos"))).UTC()
		zone := time.FixedZone("z", rapid.IntRange(-14*4, 14*4).Draw(t, "zoneQ")*15*60)
		for _, c := range []struct {
			text string
			want time.Time
		}{
			{at.In(zone).Format(time.RFC3339), at.Truncate(time.Second)},
			{at.In(zone).Format(time.RFC3339Nano), at},
		} {
			got, err := parseTimestamp("t", c.text)
			if err != nil || !got.Equal(c.want) || got.Location() != time.UTC {
				t.Fatalf("parseTimestamp(%q) = %v, %v; want %v", c.text, got, err, c.want)
			}
		}
	})
}
