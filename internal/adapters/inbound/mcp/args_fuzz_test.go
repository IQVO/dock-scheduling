package mcp

import (
	"errors"
	"strings"
	"testing"
	"time"
)

// FuzzRequireTime: any text never panics; an accepted value is the UTC instant of the RFC
// 3339 reading; blank is refused; every refusal is a typed invalid argument.
func FuzzRequireTime(f *testing.F) {
	for _, s := range []string{"", "2026-11-06T08:00:00Z", "2026-11-06T08:00:00+02:00", "yesterday", "2026-02-30T00:00:00Z"} {
		f.Add(s)
	}
	f.Fuzz(func(t *testing.T, s string) {
		got, err := requireTime("windowStart", s)
		if err != nil {
			if !errors.Is(err, errInvalidArgument) {
				t.Fatalf("requireTime(%q): untyped refusal %v", s, err)
			}
			return
		}
		want, perr := time.Parse(time.RFC3339, s)
		if s == "" || perr != nil || !got.Equal(want) || got.Location() != time.UTC {
			t.Fatalf("requireTime(%q) = %v, want %v (%v)", s, got, want, perr)
		}
	})
}

// FuzzRescheduleAndBookCommands: the write inputs never panic on any text; an accepted
// command carries the input's own values and UTC window bounds; a refusal is a typed invalid
// argument. A negative expectedVersion or a blank appointment id is never accepted.
func FuzzRescheduleAndBookCommands(f *testing.F) {
	f.Add("appt-1", "D1", "2026-11-06T08:00:00Z", "2026-11-06T09:00:00Z", int64(1))
	f.Add("", "", "", "", int64(-1))
	f.Add("a", "b", "2026-11-06T08:00:00+01:00", "x", int64(0))
	f.Fuzz(func(t *testing.T, id, door, start, end string, version int64) {
		cmd, err := rescheduleInput{AppointmentID: id, DoorCode: door, WindowStart: start, WindowEnd: end, ExpectedVersion: version}.command()
		if err != nil {
			if !errors.Is(err, errInvalidArgument) {
				t.Fatalf("reschedule: untyped refusal %v", err)
			}
		} else if id == "" || version < 0 || cmd.AppointmentID != id || cmd.DoorCode != door || cmd.ExpectedVersion != version ||
			cmd.WindowStart.Location() != time.UTC || cmd.WindowEnd.Location() != time.UTC {
			t.Fatalf("reschedule accepted %q/%d as %+v", id, version, cmd)
		}
		book, err := bookInput{DoorCode: door, Carrier: id, WindowStart: start, WindowEnd: end}.command()
		if err != nil {
			if !errors.Is(err, errInvalidArgument) {
				t.Fatalf("book: untyped refusal %v", err)
			}
		} else if book.DoorCode != door || book.Carrier != id || book.WindowStart.Location() != time.UTC {
			t.Fatalf("book accepted %q as %+v", door, book)
		}
	})
}

// FuzzResourceSegment: the one model-supplied URI segment of each resource template: no
// panic; an accepted segment is non-empty, holds no slash, and rebuilds exactly the URI
// (prefix + segment + suffix), so nothing outside the template is ever read as a segment.
func FuzzResourceSegment(f *testing.F) {
	templates := []struct{ prefix, suffix string }{
		{"dock://sites/", "/calendar"}, {"dock://sites/", "/at-risk"}, {"dock://appointments/", ""},
	}
	for _, s := range []string{
		"dock://sites/WH1/calendar", "dock://sites/WH1/at-risk", "dock://appointments/appt-1", "dock://sites//calendar",
		"dock://sites/a/b/calendar", "dock://appointments/", "dock://appointments/a/b", "other://x",
	} {
		for i := range templates {
			f.Add(uint8(i), s)
		}
	}
	f.Fuzz(func(t *testing.T, which uint8, uri string) {
		tpl := templates[int(which)%len(templates)]
		seg, err := resourceSegment(uri, tpl.prefix, tpl.suffix, "template")
		if err != nil {
			return
		}
		if seg == "" || strings.Contains(seg, "/") || tpl.prefix+seg+tpl.suffix != uri {
			t.Fatalf("resourceSegment(%q, %q, %q) = %q", uri, tpl.prefix, tpl.suffix, seg)
		}
	})
}
