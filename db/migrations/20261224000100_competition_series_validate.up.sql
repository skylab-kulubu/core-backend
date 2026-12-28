SET LOCAL lock_timeout = '5s';

-- 20261224000000 added these NOT VALID. Validating them here, after it has
-- committed, scans the two tables while they are still read and written
-- (SHARE UPDATE EXCLUSIVE).
ALTER TABLE competitions VALIDATE CONSTRAINT competitions_series_id_fkey;
ALTER TABLE competition_audit_events VALIDATE CONSTRAINT competition_audit_events_series_id_fkey;
ALTER TABLE competition_audit_events VALIDATE CONSTRAINT competition_audit_events_subject_check;
