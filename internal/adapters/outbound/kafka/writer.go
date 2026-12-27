// Package kafka holds the outbound Kafka adapters. The outbox relay publishes
// through the Writer built here; the topic is chosen per message, never on the
// Writer, so one Writer serves the events and analytics topics.
package kafka

import (
	"strings"

	kafkago "github.com/segmentio/kafka-go"
)

// NewWriter builds the shared Kafka writer. RequiredAcks is All and the key
// balancer is Hash, so every event of one aggregate lands on one partition in
// order (the aggregate id is the message key). AllowAutoTopicCreation matches
// the broker, which creates business topics on first write.
//
// BatchSize is 1 because the relay writes one row per WriteMessages call, so it
// can stop at the first failure. A larger batch never fills, and each call then
// waits out BatchTimeout (kafka-go's default is 1s: one event per second).
func NewWriter(brokers string) *kafkago.Writer {
	return &kafkago.Writer{
		Addr:                   kafkago.TCP(splitBrokers(brokers)...),
		RequiredAcks:           kafkago.RequireAll,
		Balancer:               &kafkago.Hash{},
		AllowAutoTopicCreation: true,
		BatchSize:              1,
	}
}

func splitBrokers(s string) []string {
	var out []string
	for _, b := range strings.Split(s, ",") {
		if b = strings.TrimSpace(b); b != "" {
			out = append(out, b)
		}
	}
	return out
}
