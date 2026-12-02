# reschedule_plan.feature - the capacity-drop reschedule plan (ADR 0016, YF-32). A door loses its capacity: ONE stored plan proposes the earliest
# valid slot per affected appointment and lists the ones it cannot place; it changes nothing. After a person approves it, the plan is applied ONCE
# through the existing reschedule use case, and every fact it raises carries initiated_by. The plan tools are MCP-only, so these scenarios drive
# the same use cases the tools call, with the initiator the MCP adapter puts in the context.
Feature: One reschedule plan when a door closes, applied once after approval

  Background:
    Given the clock is 2030-01-07T06:00:00Z
    And site WH1 has door D-IN taking Inbound flows
    And site WH1 has door D-BOTH taking Both flows
    And site WH1 has door D-BOTH2 taking Both flows
    And ASN ASN-1 is registered
    And ASN ASN-2 is registered
    And ASN ASN-3 is registered
    And ASN ASN-4 is registered
    And appointment "first" is booked INBOUND on door D-IN from 08:00 to 10:00 for ASN-1
    And appointment "second" is booked INBOUND on door D-IN from 10:00 to 12:00 for ASN-2

  Scenario: Door closes, one plan, approved, appointments move, events carry initiated_by
    When door D-IN closes from 08:00 to 12:00 and a reschedule plan is proposed
    Then the plan is PROPOSED with 2 rows and expires at 07:00
    And the plan moves appointment "first" to door D-BOTH from 08:00 to 10:00
    And the plan moves appointment "second" to door D-BOTH from 10:00 to 12:00
    And appointment "first" is on door D-IN
    And appointment "first" is at version 1
    And the published events are DockAppointmentBooked, DockAppointmentBooked
    When agent "ops-agent" applies the plan approved by "lead-7"
    Then the plan is APPLIED with 2 rows applied
    And appointment "first" is on door D-BOTH
    And appointment "first" is at version 2
    And appointment "second" is on door D-BOTH
    And the published events are DockAppointmentBooked, DockAppointmentBooked, DockAppointmentRescheduled, DockAppointmentRescheduled
    And every DockAppointmentRescheduled carries initiated_by via mcp for the plan, approved by "lead-7" and agent "ops-agent"
    And no DockAppointmentBooked carries initiated_by

  Scenario: A plan applies once
    Given door D-IN closes from 08:00 to 12:00 and a reschedule plan is proposed
    And agent "ops-agent" applies the plan approved by "lead-7"
    When agent "ops-agent" applies the plan approved by "lead-7"
    Then the plan call is refused with plan-already-applied

  Scenario: A plan cannot be applied after its expiry and nothing moves
    Given door D-IN closes from 08:00 to 12:00 and a reschedule plan is proposed
    And time advances 61 minutes
    When agent "ops-agent" applies the plan approved by "lead-7"
    Then the plan call is refused with plan-expired
    And appointment "first" is on door D-IN
    And the published events are DockAppointmentBooked, DockAppointmentBooked

  Scenario: A row whose appointment changed since the proposal is skipped, the others still move
    Given door D-IN closes from 08:00 to 12:00 and a reschedule plan is proposed
    And the carrier of appointment "first" reports an ETA of 08:00
    When agent "ops-agent" applies the plan approved by "lead-7"
    Then the plan is APPLIED with 1 rows applied
    And plan row of appointment "first" is SKIPPED
    And appointment "first" is on door D-IN
    And appointment "second" is on door D-BOTH

  Scenario: What cannot be placed is listed with its reason and applying leaves it alone
    Given appointment "third" is booked INBOUND on door D-BOTH from 08:00 to 12:00 for ASN-3
    And appointment "fourth" is booked INBOUND on door D-BOTH2 from 08:00 to 12:00 for ASN-4
    When door D-IN closes from 08:00 to 12:00 and a reschedule plan with a 1 hour horizon is proposed
    Then the plan is PROPOSED with 2 rows and expires at 07:00
    And the plan cannot place appointment "first" because of NO_SLOT_IN_HORIZON
    And the plan cannot place appointment "second" because of NO_SLOT_IN_HORIZON
    When agent "ops-agent" applies the plan approved by "lead-7"
    Then the plan is APPLIED with 0 rows applied
    And appointment "first" is on door D-IN

  Scenario: A door nobody is booked on needs no plan
    When door D-BOTH2 closes from 08:00 to 12:00 and a reschedule plan is proposed
    Then the plan has no action
