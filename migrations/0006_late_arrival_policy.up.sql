-- 0006_late_arrival_policy.up.sql: the opt-in late-arrival policy of a site (ADR 0016, YF-33).
-- Additive: two columns with a default of 0, so every existing site keeps the policy OFF and an
-- older binary, which neither reads nor writes them, keeps working against the migrated database.
--   late_arrival_grace_minutes: 0 = policy OFF; otherwise the minutes after its window start a late
--                               appointment is still proposed the next valid slot.
--   no_show_after_minutes:      0 = a no-show is proposed right after the grace; otherwise the minutes
--                               after the window start from which it is (at least the grace, and only
--                               while the policy is on).
ALTER TABLE dock_calendars
    ADD COLUMN late_arrival_grace_minutes INTEGER NOT NULL DEFAULT 0 CHECK (late_arrival_grace_minutes BETWEEN 0 AND 1440),
    ADD COLUMN no_show_after_minutes      INTEGER NOT NULL DEFAULT 0 CHECK (no_show_after_minutes BETWEEN 0 AND 1440),
    ADD CONSTRAINT dock_calendars_late_arrival_policy CHECK (
        (late_arrival_grace_minutes = 0 AND no_show_after_minutes = 0)
        OR (late_arrival_grace_minutes > 0 AND (no_show_after_minutes = 0 OR no_show_after_minutes >= late_arrival_grace_minutes))
    );
