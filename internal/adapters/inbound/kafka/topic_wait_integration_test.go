//go:build integration

package kafka

import (
	"fmt"
	"testing"
	"time"

	"github.com/claudioed/dock-scheduling/internal/testing/kafkatest"
)

// A consumer group that joins while its topic does not exist yet must pick the
// topic up once it appears, without a restart (ADR 0018). Every consumer of the
// service starts BEFORE its topic exists; the topics and one valid message each
// appear afterwards; every group must commit past its message.
//
// The shared broker has topic auto-creation OFF, and the group coordinator is
// bootstrapped BEFORE the consumers start. Both matter:
//
//   - On an auto-creating broker the consumer's own metadata round trips create
//     the topic, so the missing-topic window never exists.
//   - On a fresh cluster the FIRST group join fails for several seconds with
//     "Group Coordinator Not Available" while the internal offsets topic
//     bootstraps; a topic appearing inside that window beats the first
//     SUCCESSFUL join and masks the defect. Bootstrapping the coordinator makes
//     the consumers' joins succeed immediately, while their topics are still
//     missing: kafka-go's leader then assigns no partitions and, with
//     WatchPartitionChanges off, nothing rebalances when a topic comes into being.

// lateConsumer is one consumer under test: its constructor and the valid
// fixture it must apply once its topic exists.
type lateConsumer struct {
	name, topicPrefix, fixture string
	build                      func(w *itWorld, topic, group string) (*Consumer, error)
}

func lateConsumers() []lateConsumer {
	return []lateConsumer{
		{"yard", YardTopic, "yard_VisitCheckedIn", func(w *itWorld, topic, group string) (*Consumer, error) {
			return NewYardConsumerForTopic(w.tr, topic, group, w.svc)
		}},
		{"facility", FacilityTopic, "facility_ZoneRegistered", func(w *itWorld, topic, group string) (*Consumer, error) {
			return NewFacilityConsumerForTopic(w.tr, topic, group, w.svc)
		}},
		{"asn", InboundReceivingTopic, "inbound_ASNRegistered", func(w *itWorld, topic, group string) (*Consumer, error) {
			return NewAsnConsumerForTopic(w.tr, topic, group, w.svc)
		}},
		{"cutoff", ProcessPathTopic, "ppm_CPTScheduleChanged", func(w *itWorld, topic, group string) (*Consumer, error) {
			return NewCutoffConsumerForTopic(w.tr, topic, group, w.svc)
		}},
		{"analytics", AnalyticsTopic, "analytics_booked", func(w *itWorld, topic, group string) (*Consumer, error) {
			return NewAnalyticsConsumerForTopic(w.tr, topic, group, &flakyProjection{})
		}},
	}
}

// TestEveryConsumerPicksUpItsTopicCreatedAfterStart is the red-first evidence
// for the topic-existence wait (ADR 0018): on a fresh cluster the sibling
// contexts' topics do not exist until their first event, and kafka-go's reader
// joined against the missing topic and stayed silent.
func TestEveryConsumerPicksUpItsTopicCreatedAfterStart(t *testing.T) {
	w := newITWorld(t)
	kafkatest.BootstrapGroupCoordinator(t)

	// No CreateTopic here on purpose: no topic may exist when the consumers start.
	late := lateConsumers()
	topics, groups := make([]string, len(late)), make([]string, len(late))
	consumers := make([]*Consumer, len(late))
	for i, l := range late {
		topics[i] = fmt.Sprintf("%s.late-itest-%d", l.topicPrefix, time.Now().UnixNano())
		groups[i] = w.group("late-" + l.name)
		c, err := l.build(w, topics[i], groups[i])
		if err != nil {
			t.Fatalf("%s consumer: %v", l.name, err)
		}
		consumers[i] = c
	}
	w.run(consumers...)

	// Leave the consumers alone against the missing topics: the group joins
	// succeed (the coordinator is up) and assign nothing.
	time.Sleep(3 * time.Second)

	for i, l := range late {
		kafkatest.CreateTopic(t, topics[i])
		kafkatest.CreateTopic(t, DeadLetterTopic(topics[i]))
		w.produce(topics[i], fixture(t, l.fixture))
	}
	for i := range late {
		w.committedPast(groups[i], topics[i], 1)
	}
}
