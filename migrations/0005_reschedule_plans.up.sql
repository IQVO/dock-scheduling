-- 0005_reschedule_plans.up.sql: the stored reschedule plan (ADR 0016). Additive:
-- two new tables, nothing existing is touched, so an older binary keeps working
-- against the migrated database.
--
-- reschedule_plans: one row per Plan aggregate. A plan is PROPOSED until it is
-- applied once (APPLIED); a PROPOSED plan past expires_at reads as EXPIRED
-- (derived, never stored). version guards every UPDATE (starts at 1, +1 when
-- the plan is applied). trigger_* record what the plan was proposed for: the
-- door and the window that lost capacity (and the closure id, when proposed
-- from one); a LATE_ARRIVAL plan has none.
CREATE TABLE reschedule_plans (
    plan_id         TEXT COLLATE "C" PRIMARY KEY CHECK (plan_id ~ '^plan-[0-9a-f]{8}-[0-9a-f]{4}-[0-9a-f]{4}-[0-9a-f]{4}-[0-9a-f]{12}$'),
    site_id         TEXT COLLATE "C" NOT NULL CHECK (btrim(site_id) <> ''),
    kind            TEXT        NOT NULL CHECK (kind IN ('CAPACITY_DROP', 'LATE_ARRIVAL')),
    status          TEXT        NOT NULL CHECK (status IN ('PROPOSED', 'APPLIED')),
    trigger_door    TEXT COLLATE "C" NOT NULL DEFAULT '',
    trigger_from    TIMESTAMPTZ,
    trigger_to      TIMESTAMPTZ,
    trigger_closure TEXT COLLATE "C" NOT NULL DEFAULT '',
    created_at      TIMESTAMPTZ NOT NULL,
    expires_at      TIMESTAMPTZ NOT NULL,
    applied_at      TIMESTAMPTZ,
    version         BIGINT      NOT NULL CHECK (version >= 1),
    CHECK (expires_at > created_at),
    CHECK ((status = 'APPLIED') = (applied_at IS NOT NULL))
);

-- reschedule_plan_rows: the appointments of a plan in apply order (position
-- 1..n). expected_version is the appointment version the proposal was made
-- against. A RESCHEDULE row carries its target (to_*), a MARK_NO_SHOW row (late-arrival
-- plans) neither, an UNPLACED row its reason, and its status is NOT_PLANNED.
CREATE TABLE reschedule_plan_rows (
    plan_id          TEXT COLLATE "C" NOT NULL REFERENCES reschedule_plans (plan_id) ON DELETE CASCADE,
    position         INTEGER     NOT NULL CHECK (position >= 1),
    appointment_id   TEXT COLLATE "C" NOT NULL,
    expected_version BIGINT      NOT NULL CHECK (expected_version >= 1),
    action           TEXT        NOT NULL CHECK (action IN ('RESCHEDULE', 'UNPLACED', 'MARK_NO_SHOW')),
    from_door        TEXT COLLATE "C" NOT NULL,
    from_start       TIMESTAMPTZ NOT NULL,
    from_end         TIMESTAMPTZ NOT NULL,
    to_door          TEXT COLLATE "C" NOT NULL DEFAULT '',
    to_start         TIMESTAMPTZ,
    to_end           TIMESTAMPTZ,
    reason           TEXT        NOT NULL DEFAULT '',
    status           TEXT        NOT NULL CHECK (status IN ('PENDING', 'APPLIED', 'FAILED', 'SKIPPED', 'NOT_PLANNED')),
    outcome          TEXT        NOT NULL DEFAULT '',
    PRIMARY KEY (plan_id, position),
    CHECK (action <> 'RESCHEDULE' OR (to_door <> '' AND to_start IS NOT NULL AND to_end IS NOT NULL)),
    CHECK (action <> 'UNPLACED' OR (reason <> '' AND status = 'NOT_PLANNED'))
);

-- A plan of a site is looked up by id; the appointment index answers "which
-- plans mention this appointment".
CREATE INDEX idx_reschedule_plan_rows_appointment ON reschedule_plan_rows (appointment_id);
