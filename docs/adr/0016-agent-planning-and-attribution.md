# ADR 0016: Agent planning: attributed appointment facts, a stored reschedule plan, a late-arrival policy and a dock briefing

## Status

Accepted (2026-12-02). Wave 2 of the agentic-gap plan (`.hermes/plans/2026-12-02_073500-agentic-gap-mcp-agents.md`, section 4.1: YF-32, YF-33, YF-34) and the follow-up that ADR 0007 and ADR 0015 left open. It adds MCP tools only (no A2A skill: ADR 0015's two skills stay two), one table family, two optional site settings and one optional field on five published facts. Amends ADR 0004 (the catalogue's `data`), ADR 0007 (tool list) and ADR 0014 (replay classes).

## Context

ADR 0007 and ADR 0015 stamp an `initiated_by` attribution on the answer of every agent write, but the outbox publisher stamped it only on the carrier facts (ADR 0012): the appointment facts an agent raised (`DockAppointmentBooked`, `Rescheduled`, `Cancelled`) left the service without it, so a consumer could not tell an agent change from a person's. The fleet rule agent-authority asks for the stamp on the event.

The three planning features the plan names all need a proposal that a person approves before anything moves: a door closed, a carrier late, a morning to prepare. The market evidence (research A1/A4) is one plan per event, applied once after approval, and deterministic slot logic with the model only orchestrating.

## Decision

### 1. `initiated_by` on appointment facts (commit 1)

- `OutboxPublisher.PublishAppointmentEvents` reads `usecases.InitiatorFrom(ctx)` and stamps it exactly as `PublishCarrierEvents` does. REST writes, policies and sweeps carry no initiator, so their payloads are byte-identical to before.
- The optional `initiated_by` object (`via` `mcp` or `a2a`; `proposal_id`, `approved_by`, `agent_id` when supplied; omitted, never null) is a `data` field on the five facts an agent write can raise: `DockAppointmentBooked`, `Rescheduled`, `Cancelled`, `NoShow` (the plan apply below) and `AtRisk` (`report_eta`). The three yard-policy facts (`CheckedIn`, `DoorReassigned`, `Completed`) never carry it.
- Contract: an additive optional property on five schemas of `apis/asyncapi.yaml` (the oasdiff-equivalent gate `asyncapi_breaking.py` treats it as non-breaking), the pinned own copy `internal/adapters/inbound/kafka/testdata/dock-scheduling.asyncapi.yaml` is NOT touched in this change: `pinned_contract_gate.py` requires every pin to equal its producer's `develop` byte for byte (here the producer is this repository), so the copy is refreshed by the usual pin-refresh change after the merge. No consumer reads the field; the type strings are unchanged (no `.v2`).
- Proof: unit tests of the wire shape, a Postgres test of the publisher, and the MCP and A2A real-Postgres journeys now assert the stamp on the stored outbox rows.
