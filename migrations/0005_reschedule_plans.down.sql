-- 0005_reschedule_plans.down.sql: recreate the previous schema (0004) exactly.
DROP INDEX IF EXISTS idx_reschedule_plan_rows_appointment;
DROP TABLE IF EXISTS reschedule_plan_rows;
DROP TABLE IF EXISTS reschedule_plans;
