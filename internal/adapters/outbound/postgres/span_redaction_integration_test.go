//go:build integration

package postgres_test

import (
	"context"
	"fmt"
	"strings"
	"testing"

	"github.com/jackc/pgx/v5/pgxpool"
	"go.opentelemetry.io/otel"
	sdktrace "go.opentelemetry.io/otel/sdk/trace"
	"go.opentelemetry.io/otel/sdk/trace/tracetest"
	"go.opentelemetry.io/otel/trace/noop"

	"github.com/claudioed/dock-scheduling/internal/adapters/outbound/analyticsstore"
	"github.com/claudioed/dock-scheduling/internal/adapters/outbound/postgres"
	"github.com/claudioed/dock-scheduling/internal/testing/pgtest"
)

// Postgres error texts quote values; query spans must not carry them.
func TestQuerySpansNeverCarryErrorText(t *testing.T) {
	ctx := context.Background()
	rec := tracetest.NewSpanRecorder()
	otel.SetTracerProvider(sdktrace.NewTracerProvider(sdktrace.WithSpanProcessor(rec)))
	t.Cleanup(func() { otel.SetTracerProvider(noop.NewTracerProvider()) })

	url := pgtest.URL(t)
	oltp, err := postgres.NewPool(ctx, url)
	if err != nil {
		t.Fatal(err)
	}
	defer oltp.Close()
	olap, err := analyticsstore.NewPool(ctx, url)
	if err != nil {
		t.Fatal(err)
	}
	defer olap.Close()

	ctx, parent := otel.Tracer("test").Start(ctx, "parent")
	for _, pool := range []querier{{oltp}, {olap}} {
		if err := pool.QueryRowErr(ctx); err == nil || !strings.Contains(err.Error(), "s3cret") {
			t.Fatalf("want a quoting Postgres error, got %v", err)
		}
	}
	parent.End()

	failed := 0
	for _, s := range rec.Ended() {
		out := s.Status().Description + fmt.Sprint(s.Attributes())
		for _, ev := range s.Events() {
			out += fmt.Sprint(ev.Attributes)
		}
		if strings.Contains(out, "s3cret") {
			t.Errorf("span %s carries the value: %s", s.Name(), out)
		}
		if strings.Contains(out, "22P02") {
			failed++
		}
	}
	if failed < 2 {
		t.Errorf("failed query spans keeping the SQLSTATE = %d, want 2", failed)
	}
}

type querier struct{ pool *pgxpool.Pool }

func (q querier) QueryRowErr(ctx context.Context) error {
	var n int
	return q.pool.QueryRow(ctx, "SELECT CAST($1::text AS int)", "s3cret").Scan(&n)
}
