---
id: tools
title: MCP tools
sidebar_label: MCP tools
description: "Every tool, resource and prompt of the dock-scheduling MCP server with input fields, read-only or write annotation and authority level."
---

# MCP tools

`cmd/mcp` is a Model Context Protocol server over **Streamable HTTP only** (no stdio, no SSE endpoint of its own), served at `/mcp` and `/` on `MCP_ADDR` (default `:8090`). It drives the same use cases as the REST API. It is **unauthenticated** like the rest of the fleet (`TestNoAuthMiddlewareReintroduced` guards it): access control is the in-cluster boundary. The Kong route, when enabled, is `/api/mcp/dock-scheduling` rewritten to `/mcp`. The server is disabled by default in the chart (`mcp.enabled=false`).

Source: `internal/adapters/inbound/mcp/tools.go`, `tools_read.go`, `tools_write.go`, `tools_plans.go`, `tools_briefing.go`, `resources.go`, `prompts.go`, `authority.go`, [ADR 0007](/docs/adr/0007-mcp-server).

This page is written from the tool registrations in the code, not from a captured `tools/list` response; the speed rules for this site forbid running the binary. `TestMCPSurfaceSensorBites` and `TestEveryMCPToolDeclaresAuthority` in `internal/architecture` guard the registrations.

Every tool declares an authority level in its `_meta` under `com.warehouse/authority`: **L1** reads facts and changes nothing; **L2** recommends: it returns a proposal and changes no appointment, door or calendar ([ADR 0016](/docs/adr/0016-agent-planning-and-attribution)); **L3** changes state, with a human confirmation held by the client and an attributable change (`TestMCPWriteToolsAreAtLeastL3`). Calendar settings, closures, operating hours and the no-show sweep are planner or cron operations and stay on REST: they are not tools.

Outputs mirror the REST bodies (camelCase, UTC RFC 3339 times, `null` for an absent optional value). A failing tool answers with the REST problem slug and detail (for example `door-double-booked`); infrastructure detail is never echoed.

## Read tools (L1, `readOnlyHint: true`)

| Tool | Input fields | Returns |
|---|---|---|
| `list_appointments` | all optional: `siteId`, `doorCode`, `state` (`BOOKED`, `CHECKED_IN`, `COMPLETED`, `CANCELLED`, `NO_SHOW`), `direction` (`INBOUND`, `OUTBOUND`), `carrierScac`, `atRisk` (true lists only at-risk), `from`, `to` (RFC 3339; windows overlapping `[from, to)`), `limit` (1..500, default 100), `cursor` | A page `{items, nextCursor}` ordered by window start. |
| `get_appointment` | `appointmentId` (`appt-<uuid>`, required) | One appointment: door, window, carrier, ASNs or CPT/shipment references, state, latest ETA, arrival, `atRisk` with cause, and the `version` to pass as `expectedVersion`. |
| `get_door_availability` | `doorCode`, `from`, `to` (required; at most 14 days), `minutes` (optional, 1..240, default the site's slot granularity) | `freeWindows` and `busy` spans of the door; free windows respect operating hours and closures. |
| `get_dock_calendar` | `siteId` (required) | Settings with defaults applied, operating hours (none declared = open 24x7) and active closures. |
| `list_carriers` | all optional: `status` (`ACTIVE` or `SUSPENDED`), `limit` (1..500), `cursor` | The carrier registry ordered by SCAC, paged: `scac`, `name`, `usdot`, `mc`, `status`, `suspensionReason`, `suspendedAt`, `version` ([ADR 0012](/docs/adr/0012-carrier-registry)). |
| `get_carrier` | `scac` (required) | One registered carrier and the `version` to pass as `expectedVersion`. A SCAC that is not registered is `carrier-not-found`, which does not mean it cannot book: an unregistered SCAC is accepted. |
| `list_at_risk_appointments` | optional `siteId`, `limit`, `cursor` | `BOOKED` appointments flagged at risk (cause `LATE_ETA` or `DOOR_REASSIGNED_OVERLAP`), paged. Advisory: nothing reschedules automatically. |

## Write tools (L3, `readOnlyHint: false`, idempotent)

Every write tool takes `idempotencyKey` (required, 1..128 printable ASCII; retry with the same key and arguments to get the stored answer, never a second write) and the optional attribution fields `proposalId`, `approvedBy`, `agentId` (each at most 128 characters), recorded on the write and logged as `mcp write`. Every answer is `{appointment, atRisk, initiatedBy, replayed}`: `replayed` is true when the stored answer of an earlier call was returned; `atRisk` is meaningful for `report_eta` only. The three carrier write tools answer `{carrier, created, initiatedBy, replayed}` instead (`created` is true for `register_carrier` only, when this call created the carrier).

| Tool | Annotations | Input fields | Effect |
|---|---|---|---|
| `book_appointment` | `destructiveHint: false`, `idempotentHint: true` | `direction`, `doorCode`, `carrier`, `windowStart`, `windowEnd`, `idempotencyKey` (required); `carrierScac`, `asnNumbers`, `cptId`, `shipmentRefs`, `expectedSealNumber` (optional) | Books a door window. INBOUND needs at least one known, not cancelled ASN; OUTBOUND a known `cptId` or `shipmentRefs`. Same checks as `POST /appointments`. |
| `reschedule_appointment` | `destructiveHint: true`, `idempotentHint: true` | `appointmentId`, `windowStart`, `windowEnd`, `idempotencyKey` (required); `doorCode` (omit to keep the door), `expectedVersion` | Moves a `BOOKED` appointment; refused with `precondition-failed` when `expectedVersion` is stale. |
| `cancel_appointment` | `destructiveHint: true`, `idempotentHint: true` | `appointmentId`, `reason` (`CARRIER_REQUEST` or `SITE_REQUEST`), `idempotencyKey` (required); `expectedVersion` | Cancels a `BOOKED` or `CHECKED_IN` appointment and frees the window. Other reasons are set by policies, never by a caller. |
| `register_carrier` | `destructiveHint: false`, `idempotentHint: true` | `scac`, `name`, `idempotencyKey` (required); `usdot` (1..8 digits), `mc` (1..8 digits, optional `MC` or `MX` prefix), attribution | Puts a carrier in the registry, `ACTIVE`; the same data again answers it with `created: false`, other data on a registered SCAC is `carrier-already-registered` (changing a carrier is REST only). Raises `CarrierRegistered`. |
| `suspend_carrier` | `destructiveHint: false`, `idempotentHint: true` | `scac`, `reason`, `idempotencyKey` (required); `expectedVersion`, attribution | Suspends a carrier: a booking or reschedule naming its SCAC is then refused with `carrier-suspended`. Appointments it already holds are not cancelled. Raises `CarrierSuspended`. |
| `reinstate_carrier` | `destructiveHint: false`, `idempotentHint: true` | `scac`, `idempotencyKey` (required); `expectedVersion`, attribution | Lets a suspended carrier book again. Raises `CarrierReinstated`. |
| `report_eta` | `destructiveHint: false`, `idempotentHint: true` | `appointmentId`, `etaAt`, `idempotencyKey` (required); `source` (at most 64 characters, default `mcp`) | Records the carrier's latest ETA on a `BOOKED` appointment; a late ETA flags it at risk once for this report. Nothing is rescheduled. |

An appointment's arrival, check-in and door release are never tools: they are facts applied from the yard.

## The reschedule plan (ADR 0016)

A door loses its capacity (a repair, a tripped interlock). `propose_reschedule_plan` stores ONE plan and `apply_reschedule_plan` executes it once, after a person approved that exact plan. The slot logic is deterministic code (`internal/domain/dockplan`) over the calendar's own availability and the same booking rules as `reschedule_appointment`; no model runs inside the service.

| Tool | Level | Annotations | Input fields | Effect |
|---|---|---|---|---|
| `propose_reschedule_plan` | **L2** | `readOnlyHint: true` | `siteId` (required); either `doorCode` + `from` + `to` (the closed window, at most 14 days) or `closureId`; `horizonHours` (optional, 1..336, default 72) | Returns ONE stored plan (`planId`, `expiresAt` one hour on, status `PROPOSED`): per affected active appointment of the door the earliest valid slot of the same length (`RESCHEDULE` row with `to`), never before its own window start or now and starting at most `horizonHours` after that; and the appointments that cannot be placed as `UNPLACED` rows with a `reason` (`NO_SLOT_IN_HORIZON`, `NO_DOOR_FOR_DIRECTION`, `CARRIER_SUSPENDED`, `NOT_RESCHEDULABLE`). Nothing affected: status `NO_ACTION`, no `planId`, nothing stored. It writes only the plan row; no appointment, door or calendar changes. Call it BEFORE scheduling the closure, which is refused while appointments cover it. |
| `apply_reschedule_plan` | **L3** | `destructiveHint: true`, `idempotentHint: true` | `planId`, `idempotencyKey` (required); `proposalId` (default: the plan id), `approvedBy`, `agentId` | Runs the reschedule use case for every `RESCHEDULE` row in plan order, inside the idempotency guard, with the version the proposal saw. A row whose appointment changed since (another version, no longer `BOOKED`) is `SKIPPED` with the reason; a row the calendar now refuses is `FAILED` with the refusal; the others still move. The plan becomes `APPLIED` and can never be applied again (`plan-already-applied`); past its expiry it is refused (`plan-expired`). Every `DockAppointmentRescheduled` it raises carries `initiated_by`. |

### The pre-shift dock briefing (ADR 0016)

`get_dock_briefing` (L1, read-only) answers what a dock planner looks at before a shift, for one site and day, in one read.

| Tool | Level | Annotations | Input fields | Effect |
|---|---|---|---|---|
| `get_dock_briefing` | **L1** | `readOnlyHint: true` | `siteId`, `date` (YYYY-MM-DD) (required); `timezone` (IANA name, default `UTC`: whose day it is, 23 or 25 hours when the clocks change) | `counts` (exact) and four lists, each cut at 50 rows (`truncated`): **`overbookedHours`**, the hours with more active appointments (BOOKED, CHECKED_IN) than doors that can take a truck (a door closed or outside its operating hours for any part of an hour counts as closed for it; door double booking is refused at booking, so this list only fills when a closure or the hours changed under existing bookings, for example after a physical door change); **`missingReferences`**, the BOOKED appointments the booking rule (`References.Check`) would refuse today against the local copies: `UNKNOWN_OR_CANCELLED_ASN` (the ASNs in `detail`) or `MISSING_OUTBOUND_REFERENCE` (no shipment reference and no known cpt id); **`atRisk`**, the BOOKED appointments flagged at risk, the listing behind `list_at_risk_appointments`, with cause and ETA; **`suspendedCarriers`**, the suspended carriers that still hold BOOKED appointments of the day, with those appointments. It changes nothing. |

An out-of-range day is refused with `invalid-briefing-query` (FINAL, [ADR 0014](/docs/adr/0014-idempotency-replay-classes)); a bad `date` or `timezone` with `invalid-argument`. The prompt `pre_shift_dock_briefing` carries the procedure.

### The late-arrival policy (opt-in, ADR 0016)

`propose_late_arrival_actions` is the second proposal of the same plan. A site opts in by declaring `lateArrivalGraceMinutes` above 0 (and optionally `noShowAfterMinutes`) in its calendar settings (`PUT /sites/{siteId}/dock-calendar/settings`, `get_dock_calendar` shows both); with the default 0 the tool answers `NO_ACTION` and proposes nothing. Both durations count from the start of the booked window.

| Tool | Level | Annotations | Input fields | Effect |
|---|---|---|---|---|
| `propose_late_arrival_actions` | **L2** | `readOnlyHint: true` | `siteId` (required); `horizonHours` (optional, 1..336, default 72) | For the BOOKED appointments of the site that have not arrived and whose window started (at most seven days back): inside the grace (`lateArrivalGraceMinutes`) the next valid slot as in the capacity-drop plan (`RESCHEDULE` rows, or `UNPLACED` rows with the reason); from the no-show instant (`noShowAfterMinutes`, 0 = right after the grace) a `MARK_NO_SHOW` row that frees the door. Between the grace and the no-show instant nothing is proposed yet. ONE stored plan of kind `LATE_ARRIVAL` (id, one hour expiry), no trigger. Policy OFF or nothing late: `NO_ACTION`, nothing stored. It moves nothing and marks nothing. |

There is no tool of its own to apply it: `apply_reschedule_plan` runs the plan, the reschedule use case for a `RESCHEDULE` row and the no-show use case for a `MARK_NO_SHOW` row, which is `FAILED` when the site's policy no longer says no-show for it (the policy was turned off or widened since). The facts it raises (`DockAppointmentRescheduled`, `DockAppointmentNoShow`) carry `initiated_by`. The no-show sweep (CronJob, REST) is unchanged: it still marks no-shows after window end plus `noShowGraceMinutes` whether or not the policy is on; the policy only lets a person free the door earlier. The prompt `handle_late_arrivals` carries the procedure.

`plan-not-found`, `invalid-plan-id`, `invalid-plan-request`, `unknown-closure` and `closure-already-lifted` are the other typed refusals; their replay classes are in [ADR 0014](/docs/adr/0014-idempotency-replay-classes). The prompt `reschedule_after_door_closure` carries the procedure. The ops agent (a later change) reaches the plan through these tools; the A2A card keeps its two skills.

## Resources

Scoped read models (L1 by nature, JSON), each backed by the same use case as the matching tool:

| URI template | Content |
|---|---|
| `dock://sites/{siteId}/calendar` | One site's dock calendar. |
| `dock://sites/{siteId}/at-risk` | The first page (100) of the site's at-risk appointments. |
| `dock://appointments/{appointmentId}` | One appointment. |

## Prompts

| Prompt | Purpose |
|---|---|
| `plan_dock_booking` | Procedure for booking or moving a carrier visit: read the calendar rules, find a free door window, check the ASN is on no other appointment, confirm with a person, book with an idempotency key, read the typed refusals. |
| `reschedule_after_door_closure` | Procedure for a door that loses its capacity: propose ONE stored plan, show every row to a person, apply it once after approval, read the outcome row by row. |
| `handle_late_arrivals` | Procedure for the opt-in late-arrival policy: propose ONE stored plan (next slot, or no-show to free the door), show every row to a person, apply it once after approval. |
| `pre_shift_dock_briefing` | Procedure for the start of a shift: read the dock briefing of a site and day and report it list by list, changing nothing. |
| `triage_at_risk_appointments` | Procedure for at-risk appointments: read the cause, compare the ETA with the window, propose a concrete reschedule, wait for confirmation, escalate when no ETA was reported. |

## Operating notes

- `cmd/mcp` starts no outbox relay and no consumer. Its writes enqueue outbox rows that the relay of `cmd/api` (or `cmd/relay`) drains; keep one running.
- It needs `DATABASE_URL` and `KAFKA_BROKERS` (for `/readyz`) and applies the embedded migrations at boot. See [Configuration](/docs/operations/configuration).
- The MCP server is not HPA-scalable: the Streamable HTTP handler keeps per-process session state.
- Tool calls are wrapped in an `mcp.tool <name>` span through the global OTel tracer; no provider is installed, so spans are not exported (see [Observability](/docs/operations/observability)).
