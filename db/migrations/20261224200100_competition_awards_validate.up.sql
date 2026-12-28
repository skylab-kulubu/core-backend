SET LOCAL lock_timeout = '5s';

-- 20261224200000 added these NOT VALID. Validating them here, after it has
-- committed, scans the two tables while they are still read and written
-- (SHARE UPDATE EXCLUSIVE).
ALTER TABLE competition_result_rows VALIDATE CONSTRAINT competition_result_rows_awards_check;
ALTER TABLE competition_audit_events VALIDATE CONSTRAINT competition_audit_events_kind_check;
