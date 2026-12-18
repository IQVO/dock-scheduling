package kafka

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"log/slog"
	"sort"
	"strings"
	"testing"
	"time"

	"pgregory.net/rapid"

	"github.com/claudioed/dock-scheduling/internal/analytics/adherence"
	"github.com/claudioed/dock-scheduling/internal/application/repository"
	"github.com/claudioed/dock-scheduling/internal/domain/dockappointment"
	"github.com/claudioed/dock-scheduling/internal/domain/shared"
)

// fzUseCases is a never-failing stand-in for every use case the consumers drive (and for the
// analytics projection). With it, every outcome of HandleMessage is a deterministic one:
// not a CloudEvent, an unhandled type, or a poison payload of a handled type.
type fzUseCases struct{ err error }

func (f fzUseCases) ConsumeVisitCheckedIn(context.Context, string, string, string, string, time.Time) error {
	return f.err
}
func (f fzUseCases) ConsumeVisitRejected(context.Context, string, string, string) error { return f.err }
func (f fzUseCases) ConsumeTrailerDocked(context.Context, string, string, string, string, time.Time) error {
	return f.err
}
func (f fzUseCases) ConsumeTrailerUndocked(context.Context, string, string, string, time.Time) error {
	return f.err
}
func (f fzUseCases) ConsumeZoneRegistered(context.Context, string, string, string) error {
	return f.err
}
func (f fzUseCases) ConsumeSlotRegistered(context.Context, string, string, string, string, string, string) error {
	return f.err
}
func (f fzUseCases) ConsumeSlotDecommissioned(context.Context, string, string) error { return f.err }
func (f fzUseCases) ConsumeAsnRegistered(context.Context, string, string, time.Time) error {
	return f.err
}
func (f fzUseCases) ConsumeAsnCancelled(context.Context, string, string) error { return f.err }
func (f fzUseCases) ConsumeCptSchedule(context.Context, string, string, string, []repository.Cutoff) error {
	return f.err
}
func (f fzUseCases) Apply(context.Context, adherence.Event) (bool, error) { return f.err == nil, f.err }

// fzTB is what testing.TB and *rapid.T share.
type fzTB interface {
	Helper()
	Fatalf(format string, args ...any)
}

func fzConsumers(tb fzTB, uc fzUseCases) []*Consumer {
	tb.Helper()
	tr := Transport{
		Readers:     func(string, string) Reader { return newFakeReader() },
		DeadLetters: func(string) DeadLetterWriter { return &fakeDLQ{} },
		Logger:      slog.New(slog.NewTextHandler(&bytes.Buffer{}, nil)),
	}
	var out []*Consumer
	for _, build := range []func() (*Consumer, error){
		func() (*Consumer, error) { return NewYardConsumer(tr, "g-yard", uc) },
		func() (*Consumer, error) { return NewFacilityConsumer(tr, "g-facility", uc) },
		func() (*Consumer, error) { return NewAsnConsumer(tr, "g-asn", uc) },
		func() (*Consumer, error) { return NewCutoffConsumer(tr, "g-cpt", uc) },
		func() (*Consumer, error) { return NewAnalyticsConsumer(tr, "g-analytics", uc) },
	} {
		c, err := build()
		if err != nil {
			tb.Fatalf("build consumer: %v", err)
		}
		out = append(out, c)
	}
	return out
}

// fzTypes are the CloudEvents types the five consumers dispatch on, sorted, plus one they ignore.
func fzTypes(tb fzTB) []string {
	tb.Helper()
	seen := map[string]bool{"com.warehouse.wms.somebody.else.Unrelated": true}
	for _, c := range fzConsumers(tb, fzUseCases{}) {
		for typ := range c.Handlers {
			seen[typ] = true
		}
	}
	out := make([]string, 0, len(seen))
	for typ := range seen {
		out = append(out, typ)
	}
	sort.Strings(out)
	return out
}

// fzEnvelope is a valid CloudEvents 1.0 structured message around arbitrary data.
func fzEnvelope(id, typ, subject string, data []byte) []byte {
	env := map[string]any{
		"specversion": "1.0", "id": id, "source": "/fuzz", "type": typ,
		"time": "2026-11-05T14:00:00Z", "datacontenttype": "application/json",
	}
	if subject != "" {
		env["subject"] = subject
	}
	if json.Valid(data) {
		env["data"] = json.RawMessage(data)
	} else {
		env["data"] = string(data)
	}
	b, err := json.Marshal(env)
	if err != nil {
		return nil
	}
	return b
}

// fzPoisonOrNil reports whether err is an acceptable outcome for a never-failing use case:
// success, or a poison classification (dead-letter, never retried).
func fzPoisonOrNil(err error) bool {
	var poison *deadLetterError
	return err == nil || errors.As(err, &poison)
}

// fzFixtureSeeds adds every embedded real event as a seed: its type's index, id, subject and data.
func fzFixtureSeeds(f *testing.F, types []string, add func(idx uint8, id, subject string, data []byte)) {
	entries, err := testdata.ReadDir("testdata")
	if err != nil {
		f.Fatal(err)
	}
	for _, e := range entries {
		if !strings.HasSuffix(e.Name(), ".json") {
			continue
		}
		raw, err := testdata.ReadFile("testdata/" + e.Name())
		if err != nil {
			f.Fatal(err)
		}
		var env struct {
			ID, Type, Subject string
			Data              json.RawMessage
		}
		if err := json.Unmarshal(raw, &env); err != nil {
			f.Fatalf("%s: %v", e.Name(), err)
		}
		if idx := sort.SearchStrings(types, env.Type); idx < len(types) && types[idx] == env.Type {
			add(uint8(idx), env.ID, env.Subject, env.Data)
		}
	}
}

// FuzzConsumersHandleEventData: a valid CloudEvents envelope around ANY data, subject and id
// never panics a consumer, and with never-failing use cases the outcome is nil or a poison
// classification: a deterministic problem is dead-lettered, never retried forever.
func FuzzConsumersHandleEventData(f *testing.F) {
	types := fzTypes(f)
	consumers := fzConsumers(f, fzUseCases{})
	fzFixtureSeeds(f, types, func(idx uint8, id, subject string, data []byte) { f.Add(idx, id, subject, data) })
	typeIdx := func(typ string) uint8 { return uint8(sort.SearchStrings(types, typ)) }
	f.Add(typeIdx(TypeVisitRejected), "e-1", "", []byte(`{}`))
	f.Add(typeIdx(TypeASNRegistered), "e-2", "", []byte(`{"asn_number":"A1","expected_arrival":"soon"}`))
	f.Add(typeIdx(TypeLocationSlotRegistered), "e-3", "", []byte(`{"role":"Dock","locationCode":"D1"}`))
	f.Add(typeIdx(TypeCPTScheduleChanged), "e-4", "", []byte(`{"site_id":"WH1","cutoffs":[{"cpt_id":""}]}`))
	f.Add(typeIdx(TypeVisitCheckedIn), "e-5", "", []byte(`"a string"`))
	f.Add(uint8(0), "", "", []byte(`null`))
	f.Add(uint8(1), "ev-1", "s", []byte(`[]`))
	f.Add(uint8(3), "ev-3", "s", []byte(`not json`))
	f.Fuzz(func(t *testing.T, typeIdx uint8, id, subject string, data []byte) {
		typ := types[int(typeIdx)%len(types)]
		raw := fzEnvelope(id, typ, subject, data)
		if raw == nil {
			t.Skip()
		}
		for _, c := range consumers {
			if err := c.HandleMessage(context.Background(), raw); !fzPoisonOrNil(err) {
				t.Fatalf("%s returned a retryable error %v for a never-failing use case (type %s, data %q)", c.Name, err, typ, data)
			}
		}
	})
}

// FuzzConsumersHandleRawMessage: any bytes on the topic never panic a consumer and are
// skipped (nil): a message that is not a CloudEvent has no type to dead-letter under.
func FuzzConsumersHandleRawMessage(f *testing.F) {
	consumers := fzConsumers(f, fzUseCases{})
	entries, err := testdata.ReadDir("testdata")
	if err != nil {
		f.Fatal(err)
	}
	for _, e := range entries {
		if strings.HasSuffix(e.Name(), ".json") {
			raw, _ := testdata.ReadFile("testdata/" + e.Name())
			f.Add(raw)
		}
	}
	f.Add([]byte(``))
	f.Add([]byte(`{}`))
	f.Add([]byte(`{"specversion":"0.3","id":"1","source":"/s","type":"t"}`))
	f.Add([]byte{0x00, 0xff, '{'})
	f.Fuzz(func(t *testing.T, raw []byte) {
		for _, c := range consumers {
			err := c.HandleMessage(context.Background(), raw)
			if !fzPoisonOrNil(err) {
				t.Fatalf("%s returned a retryable error %v for raw %q", c.Name, err, raw)
			}
			if err != nil && !json.Valid(raw) {
				t.Fatalf("%s dead-lettered bytes that are not even JSON: %q", c.Name, raw)
			}
		}
	})
}

// TestHandlerErrorClassificationProp: the error a use case returns decides the message's
// fate. A deterministic refusal (invalid value objects, a payload that can never apply) is
// poison and is dead-lettered; anything else (a lost race, an outage, a cancelled context)
// is returned UNCHANGED for the capped retry, never dead-lettered, so a message is never
// lost to a transient failure.
func TestHandlerErrorClassificationProp(t *testing.T) {
	poison := []error{
		shared.ErrInvalidDoorCode, shared.ErrInvalidSiteID, shared.ErrInvalidCarrier, shared.ErrInvalidDirection, shared.ErrInvalidDockFlow,
		dockappointment.ErrInvalidAppointmentID, dockappointment.ErrInvalidWindow, dockappointment.ErrDuplicateAsn, dockappointment.ErrInvalidRefs,
		dockappointment.ErrInvalidReason, dockappointment.ErrDoorDoubleBooked, dockappointment.ErrAsnAlreadyScheduled,
		adherence.ErrInvalidEvent, adherence.ErrRejected, errInvalidPayload,
	}
	transient := []error{dockappointment.ErrConcurrentUpdate, dockappointment.ErrIllegalTransition, context.Canceled, context.DeadlineExceeded, errors.New("connection reset")}
	yard, err := yardFixture()
	if err != nil {
		t.Fatal(err)
	}
	rapid.Check(t, func(t *rapid.T) {
		isPoison := rapid.Bool().Draw(t, "poison")
		base := rapid.SampledFrom(transient).Draw(t, "transient")
		if isPoison {
			base = rapid.SampledFrom(poison).Draw(t, "poisonErr")
		}
		wrapped := rapid.Bool().Draw(t, "wrapped")
		failure := base
		if wrapped {
			failure = fmt.Errorf("use case: %w", base)
		}
		c := fzConsumers(t, fzUseCases{err: failure})[0] // the yard consumer
		got := c.HandleMessage(context.Background(), yard)
		var dl *deadLetterError
		switch {
		case isPoison && !errors.As(got, &dl):
			t.Fatalf("deterministic refusal %v was returned as retryable: %v", failure, got)
		case isPoison && !errors.Is(got, base):
			t.Fatalf("dead letter lost its cause: %v does not wrap %v", got, base)
		case !isPoison && errors.As(got, &dl):
			t.Fatalf("transient failure %v was dead-lettered", failure)
		case !isPoison && !errors.Is(got, base):
			t.Fatalf("transient failure %v came back as %v", failure, got)
		}
	})
}

func yardFixture() ([]byte, error) { return testdata.ReadFile("testdata/yard_VisitRejected.json") }
