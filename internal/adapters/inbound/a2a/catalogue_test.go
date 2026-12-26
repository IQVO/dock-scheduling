package a2a

import (
	"context"
	"errors"
	"fmt"
	"net/http"
	"os"
	"reflect"
	"regexp"
	"sort"
	"strings"
	"testing"

	"github.com/claudioed/dock-scheduling/internal/application/ports"
	"github.com/claudioed/dock-scheduling/internal/application/usecases"
	"github.com/claudioed/dock-scheduling/internal/domain/dockappointment"
	"github.com/claudioed/dock-scheduling/internal/domain/shared"
)

const restErrorsPath = "../http/errors.go"

// restEntry is one line of the REST problem catalogue, read from its source
// text (an inbound adapter may not import a sibling, even in a test).
type restEntry struct {
	status      int
	slug, title string
	replay      string
}

var (
	restLine = regexp.MustCompile(`(?m)^\t\{([a-zA-Z]+\.Err[A-Za-z]+), (conflict|unprocessable|badRequest|notFound)\("([a-z0-9-]+)", "([^"]*)"\), (replay[A-Za-z]+)\}`)
	restPre  = regexp.MustCompile(`(?m)^\t\{(usecases\.ErrPreconditionFailed), problem\{http\.StatusPreconditionFailed, "([a-z0-9-]+)", "([^"]*)"\}, (replay[A-Za-z]+)\}`)
	statuses = map[string]int{"conflict": 409, "unprocessable": 422, "badRequest": 400, "notFound": 404}
)

func readRestCatalogue(t *testing.T) map[string]restEntry {
	t.Helper()
	src, err := os.ReadFile(restErrorsPath)
	if err != nil {
		t.Fatalf("read the REST catalogue: %v", err)
	}
	out := map[string]restEntry{}
	for _, m := range restLine.FindAllStringSubmatch(string(src), -1) {
		out[m[1]] = restEntry{statuses[m[2]], m[3], m[4], m[5]}
	}
	for _, m := range restPre.FindAllStringSubmatch(string(src), -1) {
		out[m[1]] = restEntry{http.StatusPreconditionFailed, m[2], m[3], m[4]}
	}
	if len(out) < 40 {
		t.Fatalf("parsed only %d REST catalogue entries: the regexp no longer matches errors.go (vacuous pass refused)", len(out))
	}
	return out
}

// TestCatalogueMatchesTheRestCatalogue pins the SAME status, slug, title and
// replay class as the REST adapter for every typed error both surfaces map, so
// a delegating agent sees the outcome a REST caller would (ADR 0014, D-10).
func TestCatalogueMatchesTheRestCatalogue(t *testing.T) {
	rest := readRestCatalogue(t)
	adapterOwned := map[string]bool{"errInvalidArgument": true, "usecases.ErrIdempotencyKeyRequired": true, "usecases.ErrIdempotencyKeyInvalid": true,
		"usecases.ErrIdempotencyKeyReused": true, "usecases.ErrInvalidInitiator": true, "dockappointment.ErrInvalidAppointmentID": true}
	for _, e := range problemCatalog() {
		if adapterOwned[e.name] {
			continue
		}
		want, ok := rest[e.name]
		if !ok {
			t.Errorf("%s is not in the REST catalogue: the A2A surface must not invent a problem type", e.name)
			continue
		}
		got := restEntry{e.status, e.slug, e.title, e.replay.String()}
		wantReplay := strings.ToUpper(strings.TrimPrefix(want.replay, "replay"))
		if got.status != want.status || got.slug != want.slug || got.title != want.title || got.replay != wantReplay {
			t.Errorf("%s: A2A %+v differs from REST %+v (replay %s)", e.name, got, want, wantReplay)
		}
	}
}

// The name column of the catalogue is the key of the parity check above: it
// must spell the very sentinel the entry matches.
func TestCatalogueNamesSpellTheirTargets(t *testing.T) {
	src, err := os.ReadFile("mapping.go")
	if err != nil {
		t.Fatal(err)
	}
	row := regexp.MustCompile(`(?m)^\t+\{"([A-Za-z.]+)", ([A-Za-z.]+),`)
	rows := row.FindAllStringSubmatch(string(src), -1)
	if len(rows) != len(problemCatalog()) {
		t.Fatalf("found %d catalogue rows in mapping.go, the catalogue has %d", len(rows), len(problemCatalog()))
	}
	for _, m := range rows {
		if m[1] != m[2] {
			t.Errorf("catalogue row names %q but matches %q", m[1], m[2])
		}
	}
}

func TestEveryEntryDeclaresAReplayClass(t *testing.T) {
	for _, e := range problemCatalog() {
		if e.replay != replayFinal && e.replay != replayRetryable {
			t.Errorf("%s (%s) has no replay class: declare FINAL or RETRYABLE (ADR 0014)", e.name, e.slug)
		}
	}
}

func TestEverySlugIsUnique(t *testing.T) {
	seen := map[string]string{}
	for _, e := range problemCatalog() {
		if prior, dup := seen[e.slug]; dup {
			t.Errorf("slug %q is declared by %s and %s", e.slug, prior, e.name)
		}
		seen[e.slug] = e.name
	}
}

// classify stores a FINAL refusal and releases a RETRYABLE one, whatever wraps
// it; an untyped error is never stored (ADR 0014).
func TestClassifyStoresFinalAndReleasesRetryable(t *testing.T) {
	cases := []struct {
		err    error
		slug   string
		stored bool
	}{
		{dockappointment.ErrMissingOutboundRef, "missing-outbound-ref", true},
		{ports.ErrNotFound, "appointment-not-found", true},
		{usecases.ErrPreconditionFailed, "precondition-failed", true},
		{dockappointment.ErrDoorDoubleBooked, "door-double-booked", false},
		{dockappointment.ErrWindowInPast, "window-in-past", false},
		{usecases.ErrDoorNotFound, "door-not-found", false},
		{fmt.Errorf("wrapped: %w", dockappointment.ErrUnknownAsn), "unknown-asn", false},
		{shared.ErrInvalidDoorCode, "invalid-door-code", true},
	}
	for _, c := range cases {
		slug, _, ok := classify(c.err)
		if slug != c.slug || ok != c.stored {
			t.Errorf("classify(%v) = %q stored=%v, want %q stored=%v", c.err, slug, ok, c.slug, c.stored)
		}
	}
	if slug, _, ok := classify(errors.New("connection refused")); slug != "" || ok {
		t.Errorf("an untyped error must never be stored, got %q %v", slug, ok)
	}
}

func TestProblemFromErrorMapsStatusAndHidesInfrastructure(t *testing.T) {
	if p := problemFromError(context.Background(), dockappointment.ErrDoorDoubleBooked); p.Status != 409 || !strings.HasSuffix(p.Type, "/door-double-booked") {
		t.Errorf("double booking = %+v", p)
	}
	if p := problemFromError(context.Background(), &usecases.ReplayedFailure{Slug: "unknown-asn", Detail: "x"}); p.Status != 422 || p.Detail != "x" {
		t.Errorf("a replayed refusal keeps its slug, status and detail, got %+v", p)
	}
	p := problemFromError(context.Background(), errors.New("pq: password authentication failed for user dock"))
	if p.Status != 500 || strings.Contains(p.Detail, "pq:") || strings.Contains(p.Detail, "password") {
		t.Errorf("an untyped error must answer a generic 500, got %+v", p)
	}
}

// The adapter's Service seam is exactly the use cases the two skills drive:
// four reads and the two writes the contract names. A new method (a cancel, an
// ETA report, a carrier change) fails this test until the contract and the ADR
// say so (ADR 0015).
func TestServiceSeamIsExactlyTheContractSurface(t *testing.T) {
	typ := reflect.TypeOf((*Service)(nil)).Elem()
	var got []string
	for i := range typ.NumMethod() {
		got = append(got, typ.Method(i).Name)
	}
	sort.Strings(got)
	want := []string{"BookAppointment", "GetCarrier", "GetDockCalendar", "GetDoorAvailability", "ListAppointments", "RescheduleAppointment"}
	if !reflect.DeepEqual(got, want) {
		t.Fatalf("Service methods = %v, want %v", got, want)
	}
}
