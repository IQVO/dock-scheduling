-- 0006_late_arrival_policy.down.sql: drops the late-arrival policy columns (the policy goes back to OFF).
ALTER TABLE dock_calendars
    DROP CONSTRAINT dock_calendars_late_arrival_policy,
    DROP COLUMN no_show_after_minutes,
    DROP COLUMN late_arrival_grace_minutes;
