SET LOCAL lock_timeout = '5s';

-- 20261224400200 added this NOT VALID. Validating it here, after it has
-- committed, scans the ledger while it is still read and written (SHARE
-- UPDATE EXCLUSIVE).
ALTER TABLE competition_submissions VALIDATE CONSTRAINT competition_submissions_subtasks_check;
