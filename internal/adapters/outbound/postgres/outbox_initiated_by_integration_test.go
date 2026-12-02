//go:build integration

package postgres_test

import (
	"context"
	"testing"

	"github.com/claudioed/dock-scheduling/internal/adapters/outbound/postgres"
	"github.com/claudioed/dock-scheduling/internal/application/usecases"
	"github.com/claudioed/dock-scheduling/internal/testing/pgtest"
)

// An appointment fact published inside a unit of work whose context carries an
// agent initiator is stamped with initiated_by, exactly like a carrier fact; a
// REST write (no initiator) leaves the payload as it was (ADR 0016).
func TestTheAppointmentPublisherStampsInitiatedByLikeTheCarrierPath(t *testing.T) {
	pool := pgtest.NewPool(t)
	pub := postgres.NewOutboxPublisher(pool)
	ctx := context.Background()

	_, rest := booked(t, 1, "D1", 0)
	if err := pub.PublishAppointmentEvents(ctx, rest...); err != nil {
		t.Fatal(err)
	}
	by, err := usecases.NewInitiator(usecases.ViaA2A, "plan-9", "lead-7", "ops-agent")
	if err != nil {
		t.Fatal(err)
	}
	_, agent := booked(t, 2, "D1", 1)
	if err := pub.PublishAppointmentEvents(usecases.WithInitiator(ctx, by), agent...); err != nil {
		t.Fatal(err)
	}

	var stamped, plain int
	if err := pool.QueryRow(ctx, `SELECT count(*) FROM outbox WHERE payload->'data'->'initiated_by'->>'via' = 'a2a' AND payload->'data'->'initiated_by'->>'proposal_id' = 'plan-9' AND payload->'data'->'initiated_by'->>'approved_by' = 'lead-7' AND payload->'data'->'initiated_by'->>'agent_id' = 'ops-agent'`).Scan(&stamped); err != nil {
		t.Fatal(err)
	}
	if err := pool.QueryRow(ctx, `SELECT count(*) FROM outbox WHERE payload->'data' ? 'initiated_by'`).Scan(&plain); err != nil {
		t.Fatal(err)
	}
	if stamped != len(agent) || plain != len(agent) {
		t.Fatalf("stamped rows = %d, rows with the key = %d, want %d and %d (REST fact carries none)", stamped, plain, len(agent), len(agent))
	}
}
