# ADR 0017: A retired door rehomes its future appointments

## Status

Accepted (2026-12-13). Amends ADR 0002 A3 (D-7) and ADR 0004 (one more value of `DockAppointmentCancelled.reason`).

## Context

A door leaves the local door copy when facility-layout decommissions its slot (`LocationSlotDecommissioned`) or
re-registers it with another role (`LocationSlotRegistered`, `role` not `Dock`). Until now that removal only blocked
new bookings (ADR 0002 A3, D-7): the appointments already booked on the door stayed there. A carrier then arrived at a
door that no longer exists, and nobody downstream was told.

## Decision

1. **Retiring a door rehomes its future appointments, in the consumer's unit of work.** A door the copy does not hold
   as bookable (unknown, pending its zone, a non-dock slot) is only removed. Otherwise the use case takes the site's
   calendar lock, then the per-door advisory lock of the retired door (the order a closure takes), removes the door,
   then, for each BOOKED appointment of the door whose window starts at or after now (by window start), it takes the
   appointment's row without waiting (`TryLock`, `FOR UPDATE SKIP LOCKED`). A row another writer holds is skipped and
   left for the pass of §3: the retirement never waits on a row while it holds door locks. For a row it got:
   - it tries the doors of the appointment's site in door-code order (bytewise) through the reschedule path with the
     same window: the same rules as any reschedule (dock flow, calendar hours and closures, no overlap under the
     target door's lock) except the carrier rule. The service starts this move, the carrier asked for nothing, and a
     suspension keeps existing bookings (ADR 0012), so a suspended carrier's appointment moves like any other. The
     first door that takes it wins; `DockAppointmentRescheduled` is published with `previous_door_code` = the
     retired door.
   - when no door takes it, it is cancelled with the new service-only reason `DOOR_RETIRED`
     (`DockAppointmentCancelled`).
   The removal, every move or cancel, their outbox rows and the CloudEvents id claim commit together; any error that
   is not a refusal of a candidate door rolls all of it back for the redelivery.
2. **What stays.** A CHECKED_IN appointment, a BOOKED one whose window has started, and a BOOKED one whose door a
   trailer docked at (door override: the yard's dock fact set the door, the trailer is physically there) stay on the
   door, and yard-management's door facts (ActualDoorWins, CompleteOnDoorRelease) settle them. Past and terminal
   appointments are never touched. A redelivered event is a no-op (the id claim).
3. **Bounded pass, healed later.** One retirement rehomes at most 100 appointments; a row that was busy is not
   counted and is rehomed by the next pass. The rest are found by
   `RunRetiredDoorPass`: BOOKED appointments from now on, without a door override, whose door has no row in the door
   copy, at most 100 per pass, each in its own unit of work under the site's calendar lock then the row lock, and
   re-checked there (state, window start, door override, door back in the copy). It runs on the no-show sweep trigger
   after the no-show pass; the sweep response counts no-shows only, and a failure of the pass is returned with it (a
   5xx the CronJob retries). The first pass after deploy also rehomes future appointments left on doors retired
   before this change.
4. **Events.** No new type. `DockAppointmentCancelled.reason` gains `DOOR_RETIRED` (additive enum value, v1). The
   consumers read it as follows on develop (2026-12-13): yard-management folds the cancel into its appointment copy
   without reading `reason`; inbound-receiving and warehouse-planning decode only `appointment_id`, `site_id` and
   `version`; outbound-shipping consumes `DockAppointmentBooked` only. No consumer rejects an unknown reason.
5. **Storage and REST.** Migration 0007 widens the `cancellation_reason` check. REST and MCP cancel still accept
   `CARRIER_REQUEST` and `SITE_REQUEST` only; the response enum lists `DOOR_RETIRED`.

## Consequences

- A move clears the appointment's ETA and at-risk flag, as every reschedule does (ADR 0002 A6).
- Lock order. Every other writer takes a row and then a door: a reschedule (REST, MCP, plan apply) takes the row then
  the target door, a dock fact the row then the docked door. A retirement holds door locks and takes rows without
  waiting, so it closes no cycle with them; a retirement and the pass both start with the site's calendar lock (as a
  closure does), and the pass locks one row. Postgres tests run each pair at once (two retirements needing each
  other's doors; a reschedule on the retiring door; a dock fact at the door the retirement moves to; the pass against
  a retirement of its candidate door): every transaction commits first time.
- A busy appointment stays BOOKED on a door gone from the copy until the next sweep run; meanwhile a write of it that
  needs that door is refused as an unknown door.
- Rejected: taking the site's calendar lock first in every reschedule, plan apply and dock fact (it serialises every
  write of a site on one lock and keeps a plan apply's many-row hold); pre-locking the door's rows in id order before
  any door (it still cycles with a plan apply, which locks rows in plan order, and misses rows booked meanwhile).
- Rejected: flag only (the carrier still goes to a door that does not exist); cancel always (throws away capacity the
  site still has).
