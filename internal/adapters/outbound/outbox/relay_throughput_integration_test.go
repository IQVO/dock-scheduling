//go:build integration

package outbox_test

import (
	"context"
	"fmt"
	"strings"
	"testing"
	"time"

	tckafka "github.com/testcontainers/testcontainers-go/modules/kafka"

	outboundkafka "github.com/claudioed/dock-scheduling/internal/adapters/outbound/kafka"
	relay "github.com/claudioed/dock-scheduling/internal/adapters/outbound/outbox"
	"github.com/claudioed/dock-scheduling/internal/adapters/outbound/postgres"
	"github.com/claudioed/dock-scheduling/internal/domain/dockappointment"
	"github.com/claudioed/dock-scheduling/internal/testing/kafkatest"
	"github.com/claudioed/dock-scheduling/internal/testing/pgtest"
)

var _ = tckafka.Run

// The relay sends one message per WriteMessages call (that is what keeps the
// stop-at-first-failure order), so the production writer must not linger on a
// batch that will never fill: with kafka-go's 1s default BatchTimeout the
// backlog drains at one event per second.
func TestRelayDrainsABacklogThroughTheProductionWriter(t *testing.T) {
	const rows = 50
	ctx := context.Background()
	pool := pgtest.NewPool(t)
	topic := kafkatest.Topic(t, "relay-throughput")
	facts := make([]dockappointment.Event, rows)
	for i := range facts {
		header := apptHeader(2, at(5, 14, 20, 0))
		header.Appointment = fmt.Sprintf("appt-%d", i)
		facts[i] = dockappointment.CancelledEvent{Header: header, DoorCode: door1, Reason: dockappointment.CarrierRequest}
	}
	pub := postgres.NewOutboxPublisher(pool)
	err := postgres.NewUnitOfWork(pool).Do(ctx, func(ctx context.Context) error {
		return pub.PublishAppointmentEvents(ctx, facts...)
	})
	if err != nil {
		t.Fatal(err)
	}
	sink := outboundkafka.NewRelaySink(strings.Join(kafkatest.Brokers(t), ","))
	// Each row publishes an integration event and its analytics twin.
	sink.EventsTopic = topic
	sink.AnalyticsTopic = kafkatest.Topic(t, "relay-throughput-analytics")
	t.Cleanup(func() { _ = sink.Close() })
	r := relay.NewOutboxRelay(postgres.NewOutboxStore(pool), sink, nil)

	start := time.Now()
	n, err := r.RelayOnce(ctx)
	took := time.Since(start)

	if err != nil || n != rows {
		t.Fatalf("published %d of %d: %v", n, rows, err)
	}
	t.Logf("published %d rows in %s (%.1f events/s)", n, took, float64(n)/took.Seconds())
	if took > 10*time.Second {
		t.Fatalf("draining %d rows took %s, want under 10s", rows, took)
	}
	kafkatest.ReadN(t, topic, rows, 30*time.Second)
}
