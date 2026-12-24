# late_arrival_policy.feature - the opt-in late-arrival policy (ADR 0016, YF-33). It is OFF by default. With it on, a plan proposes the next valid slot
# for a late appointment inside the grace, and from the no-show instant a no-show that frees the capacity. A proposal changes nothing: the move or the
# no-show happens only when an approved plan is applied, and then every fact carries initiated_by. The plan tools are MCP-only, so these scenarios drive
# the same use cases the tools call.
Feature: A late truck is moved or marked no-show only by an approved plan, and only on a site that opted in

  Background:
    Given the clock is 2030-01-07T06:00:00Z
    And site WH1 has door D-IN taking Inbound flows
    And site WH1 has door D-BOTH taking Both flows
    And ASN ASN-1 is registered
    And ASN ASN-2 is registered
    And appointment "first" is booked INBOUND on door D-IN from 08:00 to 09:00 for ASN-1
    And appointment "second" is booked INBOUND on door D-BOTH from 08:00 to 09:00 for ASN-2

  Scenario: The policy is off by default, so a very late truck gets no proposal
    Given time advances 5 hours
    When a late-arrival plan is proposed for site WH1
    Then the plan has no action
    And appointment "first" is on door D-IN

  Scenario: Inside the grace the next valid slot is proposed and nothing moves until the plan is approved
    Given site WH1 opts into the late-arrival policy with a grace of 30 minutes and no-show after 90 minutes
    And time advances 140 minutes
    When a late-arrival plan is proposed for site WH1
    Then the plan is PROPOSED with 2 rows and expires at 09:20
    And the plan moves appointment "first" to door D-IN from 09:00 to 10:00
    And the plan moves appointment "second" to door D-BOTH from 09:00 to 10:00
    And appointment "first" is on door D-IN
    And appointment "first" is at version 1
    When agent "ops-agent" applies the plan approved by "lead-7"
    Then the plan is APPLIED with 2 rows applied
    And appointment "first" is at version 2
    And every DockAppointmentRescheduled carries initiated_by via mcp for the plan, approved by "lead-7" and agent "ops-agent"

  Scenario: Between the grace and the no-show instant nothing is proposed
    Given site WH1 opts into the late-arrival policy with a grace of 30 minutes and no-show after 90 minutes
    And time advances 3 hours
    When a late-arrival plan is proposed for site WH1
    Then the plan has no action

  Scenario: From the no-show instant a no-show is proposed, and applying it frees the capacity
    Given site WH1 opts into the late-arrival policy with a grace of 30 minutes and no-show after 90 minutes
    And time advances 210 minutes
    When a late-arrival plan is proposed for site WH1
    Then the plan marks appointment "first" no-show
    And the plan marks appointment "second" no-show
    And appointment "first" is at version 1
    When agent "ops-agent" applies the plan approved by "lead-7"
    Then appointment "first" is NO_SHOW
    And appointment "second" is NO_SHOW
    And the published events are DockAppointmentBooked, DockAppointmentBooked, DockAppointmentNoShow, DockAppointmentNoShow
    And every DockAppointmentNoShow carries initiated_by via mcp for the plan, approved by "lead-7" and agent "ops-agent"

  Scenario: A site that turns the policy off before the approval keeps its appointments
    Given site WH1 opts into the late-arrival policy with a grace of 30 minutes and no-show after 90 minutes
    And time advances 210 minutes
    And a late-arrival plan is proposed for site WH1
    And site WH1 turns the late-arrival policy off
    When agent "ops-agent" applies the plan approved by "lead-7"
    Then plan row of appointment "first" is FAILED
    And appointment "first" is at version 1
    And the published events are DockAppointmentBooked, DockAppointmentBooked
