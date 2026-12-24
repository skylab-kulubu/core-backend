SET LOCAL lock_timeout = '5s';

-- 20261223120000 added these NOT VALID. Validating them here, after it has
-- committed, scans the two tables while they are still read and written
-- (SHARE UPDATE EXCLUSIVE).
ALTER TABLE competition_entrants VALIDATE CONSTRAINT competition_entrants_status_changed_by_fkey;
ALTER TABLE competition_submissions VALIDATE CONSTRAINT competition_submissions_restores_id_fkey;
ALTER TABLE competition_submissions VALIDATE CONSTRAINT competition_submissions_restore_has_reason;
