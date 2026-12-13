-- 0007_door_retired_reason.down.sql: back to the four reasons. Fails while a row carries DOOR_RETIRED.
ALTER TABLE dock_appointments DROP CONSTRAINT dock_appointments_cancellation_reason_check;
ALTER TABLE dock_appointments ADD CONSTRAINT dock_appointments_cancellation_reason_check
    CHECK (cancellation_reason IN ('', 'CARRIER_REQUEST', 'SITE_REQUEST', 'ASN_CANCELLED', 'TURNED_AWAY'));
