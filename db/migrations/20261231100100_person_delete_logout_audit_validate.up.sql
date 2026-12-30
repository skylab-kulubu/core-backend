SET LOCAL lock_timeout = '5s';

-- 20261231100000 widened this check NOT VALID. Validating it here, after it
-- has committed, scans the table while it is still read and written
-- (SHARE UPDATE EXCLUSIVE).
ALTER TABLE team_audit_records VALIDATE CONSTRAINT team_audit_records_action_check;
