package a2a

import (
	"context"
	"errors"
	"log/slog"
	"strings"
	"testing"

	"github.com/claudioed/dock-scheduling/internal/application/usecases"
)

const lhForged = "x-1\r\nlevel=INFO msg=forged"

type lhRecorder struct{ values *[]string }

func (h lhRecorder) Enabled(context.Context, slog.Level) bool { return true }
func (h lhRecorder) WithAttrs([]slog.Attr) slog.Handler       { return h }
func (h lhRecorder) WithGroup(string) slog.Handler            { return h }
func (h lhRecorder) Handle(_ context.Context, r slog.Record) error {
	r.Attrs(func(a slog.Attr) bool {
		*h.values = append(*h.values, a.Value.String())
		return true
	})
	return nil
}

func lhRecordLogs(t *testing.T) *[]string {
	t.Helper()
	var values []string
	prev := slog.Default()
	slog.SetDefault(slog.New(lhRecorder{values: &values}))
	t.Cleanup(func() { slog.SetDefault(prev) })
	return &values
}

func lhAssertOneLine(t *testing.T, values []string, what string) {
	t.Helper()
	if len(values) == 0 {
		t.Fatalf("%s logged nothing", what)
	}
	for _, v := range values {
		if strings.ContainsAny(v, "\r\n") {
			t.Fatalf("%s: logged attribute %q holds a line break", what, v)
		}
	}
}

func TestLogHygieneUnexpectedErrorIsLoggedOnOneLine(t *testing.T) {
	values := lhRecordLogs(t)
	_ = problemFromError(context.Background(), errors.New(lhForged))
	lhAssertOneLine(t, *values, "an unexpected A2A skill error")
}

type lhRunIdem struct{}

func (lhRunIdem) Do(ctx context.Context, _, _ string, work func(context.Context) ([]byte, error), _ usecases.Failure) (usecases.Outcome, error) {
	body, err := work(ctx)
	return usecases.Outcome{Body: body}, err
}

// The attribution labels of an agent write are free-form request text: the
// audit record must keep them on one line.
func TestLogHygieneWriteAttributionIsLoggedOnOneLine(t *testing.T) {
	values := lhRecordLogs(t)
	att := attribution{IdempotencyKey: "key-1", ProposalID: "p-1" + lhForged, ApprovedBy: "lead" + lhForged, AgentID: "agent" + lhForged}
	run := func(context.Context) (appointmentChange, error) { return appointmentChange{}, nil }
	deps := Deps{Idempotency: lhRunIdem{}}
	if _, err := deps.write(context.Background(), "book_appointment", att, struct{}{}, run); err != nil {
		t.Fatal(err)
	}
	lhAssertOneLine(t, *values, "an agent write")
}
