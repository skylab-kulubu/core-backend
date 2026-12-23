SET LOCAL lock_timeout = '5s';

-- 20261224770200 added this NOT VALID. Validating it here, after it has
-- committed, scans the table while it is still read and written
-- (SHARE UPDATE EXCLUSIVE).
ALTER TABLE competition_audit_events VALIDATE CONSTRAINT competition_audit_events_kind_check;
