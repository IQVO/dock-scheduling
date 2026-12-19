package carrier_test

import (
	"errors"
	"reflect"
	"sort"
	"testing"
	"time"

	"pgregory.net/rapid"

	"github.com/claudioed/dock-scheduling/internal/domain/carrier"
)

// The model's own tables of raw input -> canonical value ("" + an error means refused). They
// are written out by hand from the documented rules (trimmed name; usdot 1..8 digits; mc
// 1..8 digits behind an optional MC/MX prefix, written back as MC<digits> or MX<digits>), so
// the model never calls NewIdentity.
type modelText struct {
	raw, canon string
	err        error
}

var (
	modelNames = []modelText{
		{"Acme", "Acme", nil}, {"  Acme  ", "Acme", nil}, {"Beta Freight", "Beta Freight", nil},
		{"", "", carrier.ErrInvalidCarrierName}, {"   ", "", carrier.ErrInvalidCarrierName}, {"bad\x00name", "", carrier.ErrInvalidCarrierName},
	}
	modelUSDOTs = []modelText{
		{"", "", nil}, {"0", "0", nil}, {" 42 ", "42", nil}, {"12345678", "12345678", nil},
		{"123456789", "", carrier.ErrInvalidUSDOT}, {"4 2", "", carrier.ErrInvalidUSDOT}, {"abc", "", carrier.ErrInvalidUSDOT},
	}
	modelMCs = []modelText{
		{"", "", nil}, {"12", "MC12", nil}, {"mc12", "MC12", nil}, {"MX 7", "MX7", nil}, {"MC-8", "MC8", nil}, {" mx00012 ", "MX00012", nil},
		{"MC", "", carrier.ErrInvalidMC}, {"MQ1", "", carrier.ErrInvalidMC}, {"123456789", "", carrier.ErrInvalidMC},
	}
	modelReasons = []modelText{
		{"unpaid", "unpaid", nil}, {"  safety audit  ", "safety audit", nil},
		{"", "", carrier.ErrInvalidSuspensionReason}, {"  ", "", carrier.ErrInvalidSuspensionReason}, {"bad\x07", "", carrier.ErrInvalidSuspensionReason},
	}
)

// carrierCoverage counts what a run of the model exercised (Hughes: test your generators).
type carrierCoverage struct{ actions, states map[string]int }

func newCarrierCoverage() *carrierCoverage {
	return &carrierCoverage{actions: map[string]int{}, states: map[string]int{}}
}

// carrierHarness drives one Carrier against an independent model: the canonical identity,
// the status, the suspension record, the version and the last change instant.
type carrierHarness struct {
	c   *carrier.Carrier
	cov *carrierCoverage
	now time.Time

	name, usdot, mc string
	suspended       bool
	reason          string
	suspendedAt     time.Time
	version         int64
	updatedAt       time.Time
}

func (h *carrierHarness) tick() time.Time {
	h.now = h.now.Add(time.Minute)
	return h.now
}

func (h *carrierHarness) hit(action string) { h.cov.actions[action]++ }

// unchanged asserts a refused (or no-op) command left the aggregate exactly as it was.
func (h *carrierHarness) unchanged(t *rapid.T, what string, before carrier.Snapshot, evs []carrier.Event) {
	if len(evs) != 0 {
		t.Fatalf("%s: a refused or no-op command raised %d events", what, len(evs))
	}
	if after := h.c.Snapshot(); !reflect.DeepEqual(before, after) {
		t.Fatalf("%s: a refused or no-op command changed the carrier\nbefore %+v\nafter  %+v", what, before, after)
	}
}

func (h *carrierHarness) header(t *rapid.T, what string, e carrier.Event, name string, at time.Time) {
	if e.EventName() != name || e.SCAC() != "ACMF" || e.CarrierVersion() != h.version || !e.OccurredAt().Equal(at) {
		t.Fatalf("%s: event %s scac %s v%d at %v, want %s ACMF v%d at %v", what, e.EventName(), e.SCAC(), e.CarrierVersion(), e.OccurredAt(), name, h.version, at)
	}
}

func drawOptional(t *rapid.T, table []modelText, label string) *modelText {
	if rapid.Bool().Draw(t, label+"Keep") {
		return nil
	}
	v := rapid.SampledFrom(table).Draw(t, label)
	return &v
}

// drawChange draws an UpdateCarrier command and what the model expects of it: the identity
// after the change and the first refusal in the documented order (name, usdot, mc).
func (h *carrierHarness) drawChange(t *rapid.T) (ch carrier.Change, name, usdot, mc string, want error) {
	name, usdot, mc = h.name, h.usdot, h.mc
	if n := drawOptional(t, modelNames, "name"); n != nil {
		ch.Name, name, want = &n.raw, n.canon, n.err
	}
	if u := drawOptional(t, modelUSDOTs, "usdot"); u != nil {
		ch.USDOT, usdot = &u.raw, u.canon
		want = orErr(want, u.err)
	}
	if m := drawOptional(t, modelMCs, "mc"); m != nil {
		ch.MC, mc = &m.raw, m.canon
		want = orErr(want, m.err)
	}
	return ch, name, usdot, mc, want
}

// orErr keeps the first refusal: the command answers the first broken field.
func orErr(first, next error) error {
	if first != nil {
		return first
	}
	return next
}

func (h *carrierHarness) checkRegistered(t *rapid.T, e carrier.Event) {
	reg, ok := e.(carrier.RegisteredEvent)
	if !ok || reg.Name != h.name || reg.USDOT != h.usdot || reg.MC != h.mc {
		t.Fatalf("update event %+v does not carry the model identity", e)
	}
	if (reg.Status == carrier.Suspended) != h.suspended || reg.Reason != h.reason || !reg.SuspendedAt.Equal(h.suspendedAt) {
		t.Fatalf("update event %+v does not carry the model status", e)
	}
}

func (h *carrierHarness) Update(t *rapid.T) {
	ch, name, usdot, mc, want := h.drawChange(t)
	before, now := h.c.Snapshot(), h.tick()
	evs, err := h.c.Update(ch, now)
	switch {
	case want != nil:
		h.hit("update-refused")
		if !errors.Is(err, want) {
			t.Fatalf("update %+v: %v, want %v", ch, err, want)
		}
		h.unchanged(t, "update-refused", before, evs)
	case name == h.name && usdot == h.usdot && mc == h.mc:
		h.hit("update-noop")
		if err != nil {
			t.Fatalf("no-op update: %v", err)
		}
		h.unchanged(t, "update-noop", before, evs)
	default:
		h.hit("update")
		if err != nil || len(evs) != 1 {
			t.Fatalf("update: %v %v", evs, err)
		}
		h.name, h.usdot, h.mc, h.version, h.updatedAt = name, usdot, mc, h.version+1, now
		h.header(t, "update", evs[0], "CarrierRegistered", now)
		h.checkRegistered(t, evs[0])
	}
}

func (h *carrierHarness) EnsureRegistered(t *rapid.T) {
	n, u, m := rapid.SampledFrom(modelNames[:3]).Draw(t, "name"), rapid.SampledFrom(modelUSDOTs[:4]).Draw(t, "usdot"), rapid.SampledFrom(modelMCs[:6]).Draw(t, "mc")
	if rapid.Bool().Draw(t, "same") { // half the time ask for exactly the registered data
		n, u, m = modelText{raw: h.name, canon: h.name}, modelText{raw: h.usdot, canon: h.usdot}, modelText{raw: h.mc, canon: h.mc}
	}
	id, err := carrier.NewIdentity(n.raw, u.raw, m.raw)
	if err != nil {
		t.Fatalf("identity %q %q %q: %v", n.raw, u.raw, m.raw, err)
	}
	before := h.c.Snapshot()
	err = h.c.EnsureRegistered(id)
	if n.canon == h.name && u.canon == h.usdot && m.canon == h.mc {
		h.hit("ensure-same")
		if err != nil {
			t.Fatalf("EnsureRegistered with the registered data: %v", err)
		}
	} else {
		h.hit("ensure-other")
		if !errors.Is(err, carrier.ErrCarrierAlreadyRegistered) {
			t.Fatalf("EnsureRegistered with other data: %v", err)
		}
	}
	h.unchanged(t, "ensure", before, nil)
}

func (h *carrierHarness) Suspend(t *rapid.T) {
	r := rapid.SampledFrom(modelReasons).Draw(t, "reason")
	before, now := h.c.Snapshot(), h.tick()
	evs, err := h.c.Suspend(r.raw, now)
	switch {
	case r.err != nil: // the reason is checked before the status
		h.hit("suspend-invalid")
		if !errors.Is(err, r.err) {
			t.Fatalf("suspend(%q): %v", r.raw, err)
		}
		h.unchanged(t, "suspend-invalid", before, evs)
	case h.suspended:
		h.hit("suspend-twice")
		if !errors.Is(err, carrier.ErrCarrierAlreadySuspended) {
			t.Fatalf("suspend twice: %v", err)
		}
		h.unchanged(t, "suspend-twice", before, evs)
	default:
		h.hit("suspend")
		if err != nil || len(evs) != 1 {
			t.Fatalf("suspend: %v %v", evs, err)
		}
		h.suspended, h.reason, h.suspendedAt, h.version, h.updatedAt = true, r.canon, now, h.version+1, now
		h.header(t, "suspend", evs[0], "CarrierSuspended", now)
		if e, ok := evs[0].(carrier.SuspendedEvent); !ok || e.Reason != r.canon || !e.SuspendedAt.Equal(now) {
			t.Fatalf("suspend event %+v, want reason %q at %v", evs[0], r.canon, now)
		}
	}
}

func (h *carrierHarness) Reinstate(t *rapid.T) {
	before, now := h.c.Snapshot(), h.tick()
	evs, err := h.c.Reinstate(now)
	if !h.suspended {
		h.hit("reinstate-active")
		if !errors.Is(err, carrier.ErrCarrierNotSuspended) {
			t.Fatalf("reinstate an active carrier: %v", err)
		}
		h.unchanged(t, "reinstate-active", before, evs)
		return
	}
	h.hit("reinstate")
	if err != nil || len(evs) != 1 {
		t.Fatalf("reinstate: %v %v", evs, err)
	}
	h.suspended, h.reason, h.suspendedAt, h.version, h.updatedAt = false, "", time.Time{}, h.version+1, now
	h.header(t, "reinstate", evs[0], "CarrierReinstated", now)
	if e, ok := evs[0].(carrier.ReinstatedEvent); !ok || !e.ReinstatedAt.Equal(now) {
		t.Fatalf("reinstate event %+v, want reinstated at %v", evs[0], now)
	}
}

func (h *carrierHarness) CheckCanBook(t *rapid.T) {
	h.hit("check-can-book")
	err := h.c.CheckCanBook()
	if h.suspended != errors.Is(err, carrier.ErrCarrierSuspended) || (!h.suspended && err != nil) {
		t.Fatalf("CheckCanBook = %v while suspended=%v", err, h.suspended)
	}
}

// check is the invariant: the aggregate reads exactly as the model, and the persisted form
// of every reachable state restores to the same carrier.
func (h *carrierHarness) check(t *rapid.T) {
	c := h.c
	status := carrier.Active
	if h.suspended {
		status = carrier.Suspended
	}
	h.cov.states[string(status)]++
	if c.Status() != status || c.Version() != h.version || c.SuspensionReason() != h.reason || !c.SuspendedAt().Equal(h.suspendedAt) ||
		c.Identity().Name() != h.name || c.Identity().USDOT() != h.usdot || c.Identity().MC() != h.mc || !c.UpdatedAt().Equal(h.updatedAt) ||
		!c.CreatedAt().Equal(propNow) || c.SCAC() != "ACMF" {
		t.Fatalf("carrier %+v diverged from the model %+v", c.Snapshot(), *h)
	}
	snap := c.Snapshot()
	back, err := carrier.Restore(snap)
	if err != nil {
		t.Fatalf("Restore(Snapshot()) of a reachable carrier: %v (%+v)", err, snap)
	}
	if !reflect.DeepEqual(snap, back.Snapshot()) {
		t.Fatalf("snapshot round trip changed the carrier\nbefore %+v\nafter  %+v", snap, back.Snapshot())
	}
}

func runCarrierModel(t *testing.T, cov *carrierCoverage) {
	rapid.Check(t, func(t *rapid.T) {
		c, evs, err := carrier.Register("ACMF", "  Acme  ", " 42 ", "mc12", propNow)
		if err != nil || len(evs) != 1 || evs[0].EventName() != "CarrierRegistered" || evs[0].CarrierVersion() != 1 {
			t.Fatalf("register: %v %v", evs, err)
		}
		h := &carrierHarness{c: c, cov: cov, now: propNow, name: "Acme", usdot: "42", mc: "MC12", version: 1, updatedAt: propNow}
		h.check(t)
		t.Repeat(map[string]func(*rapid.T){
			"Update": h.Update, "EnsureRegistered": h.EnsureRegistered, "Suspend": h.Suspend, "Reinstate": h.Reinstate,
			"CheckCanBook": h.CheckCanBook, "": h.check,
		})
	})
}

// TestCarrierModelProp: every command of the Carrier (Update, EnsureRegistered, Suspend,
// Reinstate, CheckCanBook), legal and illegal, is checked against an independent model:
// the returned error (errors.Is), the one event of an accepted change (name, SCAC, version
// after the change, instant and payload), a refused or no-op command changes nothing and
// raises nothing, and every reachable state survives Snapshot and Restore.
func TestCarrierModelProp(t *testing.T) { runCarrierModel(t, newCarrierCoverage()) }

// TestCarrierModelPropCoverage: the generators reach every command outcome and both states.
func TestCarrierModelPropCoverage(t *testing.T) {
	cov := newCarrierCoverage()
	runCarrierModel(t, cov)
	for _, a := range []string{
		"update", "update-noop", "update-refused", "ensure-same", "ensure-other", "suspend", "suspend-invalid",
		"suspend-twice", "reinstate", "reinstate-active", "check-can-book",
	} {
		if cov.actions[a] == 0 {
			t.Errorf("action outcome %q never ran: %v", a, sortedKeys(cov.actions))
		}
	}
	if cov.states[string(carrier.Suspended)] == 0 {
		t.Errorf("state SUSPENDED never reached: %v", cov.states)
	}
}

func sortedKeys(m map[string]int) []string {
	out := make([]string, 0, len(m))
	for k := range m {
		out = append(out, k)
	}
	sort.Strings(out)
	return out
}
