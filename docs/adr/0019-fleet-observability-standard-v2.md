# ADR 0019: Observability: the fleet observability standard v2

## Status

Accepted (2026-12-25).

## Context

The binaries exposed a private Prometheus registry and two adapters created spans through a global OTel tracer that no binary
installed, so nothing was traced and no log line could be joined to a request. The chart already rendered
`OTEL_EXPORTER_OTLP_ENDPOINT`, which nothing read. The fleet adopted one observability standard for every deployable.

## Decision

- Every binary (`api`, `mcp`, `a2a`, `relay`, `projector`, `reports`, `sweep`) calls `telemetry.Start` (OTLP/gRPC traces and
  metrics, W3C trace context and baggage, Go runtime metrics, non-blocking, flushed on exit). The sweep flushes before it asks
  the sidecar to quit.
- Logs are slog JSON on stdout, `LOG_LEVEL` honoured, wrapped with `telemetry.WithTraceContext`.
- Every HTTP router uses `httpobs.UseObservability`; `/healthz` and `/readyz` are excluded. The problem-document panic handler
  stays inside it. The Prometheus `/metrics` endpoint and its series are unchanged.
- The one outbound HTTP client (`cmd/sweep`) uses `otelhttp`. Both pgx pools use `otelpgx` with pool statistics, without query
  parameter values.
- Kafka: the trace context of the write is stored inside the outbox row's JSON payload (`trace`, omitted when there is none), so
  no migration is needed. The relay opens one producer span per published message and sends `traceparent` as a header; every
  consumed message runs in a consumer span that records errors. The CloudEvents envelope and payloads are unchanged.
- MCP tools and A2A skills have one span each; an unknown, client-chosen skill id is recorded as `unknown`.
- Business counters `dock_scheduling.appointment.booked|rescheduled|cancelled` with `outcome` (`accepted`, `rejected`, `error`)
  and a closed `reason`, behind `ports.Metrics`.

## Consequences

- Published messages may carry `traceparent` (and `baggage`) headers besides `content-type`. The prose in `apis/asyncapi.yaml`
  saying `content-type` is the only header is out of date; it is left for a contract change, because consumers pin that file.
- The counters count at the use case's return. A commit that fails in an outer unit of work (idempotency) after that is still
  counted as accepted.
- A message retried for a long time keeps its consumer span open until it is handled.
- Error text never reaches telemetry with its values: query spans keep only the SQLSTATE (`outbound/pgtrace`), consumer logs,
  spans and dead-letter headers use `application/errdesc`, and an MCP tool span records the problem slug only.
