# ADR 0018: Consumer groups wait for their topics before joining

## Status

Accepted (2026-12-13). Additive: no contract, schema, environment variable or readiness change. Applies the fleet fix first
made in inbound-receiving (its ADR 0028) to the five group consumers of this repository. It replaces the behaviour ADR 0009
assumption A4 described ("a topic that does not exist yet is kafka-go's internal retry, never a crash"), which was wrong for a
consumer group; the index carries the status note, ADR 0009's body is unchanged.

## Context

`cmd/api` runs four consumer group members (yard, facility, asn, cutoff) and `cmd/projector` one (analytics). Each reads a topic
written by another service (or, for analytics, by this service's own relay) that does not exist on a fresh cluster until the
producer's first event: the broker auto-creates topics on first write and no service creates one. A consumer can therefore start
before its topic exists, and on kafka-go v0.4.51 that is unrecoverable without a restart:

- `kafkago.NewReader` starts the consumer group join at **construction**, not at the first fetch.
- kafka-go's group leader tolerates a missing topic and returns a generation with **empty assignments**.
- `WatchPartitionChanges` is off (the default, and this repository's readers), so nothing triggers the rebalance when the topic
  later appears: the heartbeat keeps the empty generation alive and the reader stays silent. The `ErrorLogger` of ADR 0009 A4
  logs nothing in this state, because kafka-go sees no error.

On a fresh cluster the doors, ASNs and cutoffs never reach the local copies and the adherence report stays empty until a pod
restart.

Red-first evidence: `TestEveryConsumerPicksUpItsTopicCreatedAfterStart`
(`internal/adapters/inbound/kafka/topic_wait_integration_test.go`) starts all five consumers through the production `Transport`
against the testcontainers Kafka (`auto.create.topics.enable=false`) before any of their topics exists, creates the five topics
3 s later and publishes one valid message on each. On unmodified `develop` it fails:
`timed out waiting for the offset of it-late-yard-... to reach the end of the topic` (after the 90 s helper timeout); with the
wait all five groups commit past their message.

Two near-misses hide the defect on other setups, and the test is built around them:

- On a broker with `auto.create.topics.enable=true` the consumer's own metadata round trips create the topic, so the
  missing-topic window never exists.
- On a fresh cluster the FIRST group join fails for several seconds with `[15] Group Coordinator Not Available` while the
  internal offsets topic bootstraps; a topic appearing inside that window beats the first successful join and masks the defect.
  The test bootstraps the coordinator with a throwaway group first (`kafkatest.BootstrapGroupCoordinator`).

## Decision

1. `NewTransport` hands every consumer a `lazyReader` instead of a constructed kafka-go reader. The `lazyReader` implements
   `Reader`; its first `FetchMessage` runs `topicWait` for the consumer's OWN topic and only then builds the kafka-go reader
   (once), because the join starts inside `kafkago.NewReader`. This is the repository's only group-reader construction site
   (`kafka.go`), so the yard, facility, asn, cutoff and analytics consumers are all covered, each waiting for its own topic in
   its own goroutine. Constructing a consumer still dials nothing. A reader a test injects through `Transport.Readers` (the unit
   tests' fakes) is used as-is: the existing unit tests are unchanged.
2. Wait semantics: probe the broker metadata, capped exponential backoff (250 ms doubling to 5 s), **no upper bound**, one INFO
   log per ~10 s per consumer naming the missing topic (`consumed topics do not exist yet; the consumer group has not joined`),
   and a cancelled context returns the context error: the same clean stop a cancelled fetch already is (`Start` ignores
   `context.Canceled`). A probe error (broker down at boot) is retried exactly like a missing topic.
3. The probe never creates a topic. Each poll uses a FRESH `kafkago.Transport` (a shared transport serves metadata from its
   cached layout and would keep answering "does not exist" after the topic appeared); the transport's own discovery request asks
   for all topics and never names, or auto-creates, a missing one.
4. Topics stay OUT of `/readyz` (`BrokerCheck` is unchanged). The wait sits in the consumer's fetch path only.
5. `Close()` before the first fetch, or during the wait, releases only the dead-letter writer; a closed `lazyReader` never builds
   a reader afterwards.

## Consequences

- A fresh cluster converges without a pod restart: the first sibling event creates the topic, the wait ends, the group joins and
  the local copy fills.
- A Kafka outage at boot no longer surfaces as an `ErrorLogger` retry loop of a reader that never joined: the wait retries,
  logging at most every ~10 s per consumer. A broker going away AFTER a successful join is unchanged: the reader error returns
  from `Run` and `Start` stops the process so the orchestrator restarts it.
- The dead-letter topics (`<topic>.dlq`) are writer concerns and are untouched: the writers keep `AllowAutoTopicCreation`.
- The wait is a local copy (no shared module across repositories), as in the other fleet repositories that adopt it.
- `internal/testing/kafkatest.ReadN` builds a partition reader without a group (`Partition: 0`, no `GroupID`): it never joins a
  group, so it is not a site of this defect and is left as is.

## Out of scope

- A `/readyz` change: requiring the topics would deadlock a cold cluster (a not-ready pod receives no traffic and could never
  drive the first publish).
- kafka-go's `WatchPartitionChanges` as the alternative: a broader behavioural change than waiting once at startup, not verified
  against this defect.
- Topic creation by the service.
