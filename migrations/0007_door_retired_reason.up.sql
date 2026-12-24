-- 0007_door_retired_reason.up.sql: a retired door's appointment that no other door could take is
-- cancelled with reason DOOR_RETIRED (ADR 0017). Additive: the set of accepted reasons only grows.
ALTER TABLE dock_appointments DROP CONSTRAINT dock_appointments_cancellation_reason_check;
ALTER TABLE dock_appointments ADD CONSTRAINT dock_appointments_cancellation_reason_check
    CHECK (cancellation_reason IN ('', 'CARRIER_REQUEST', 'SITE_REQUEST', 'ASN_CANCELLED', 'TURNED_AWAY', 'DOOR_RETIRED'));
