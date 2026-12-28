SET LOCAL lock_timeout = '5s';

-- 20261222200000 widened this check NOT VALID. Validating it here, after it
-- has committed, scans the audit record while it is still read and written
-- (SHARE UPDATE EXCLUSIVE). The check ends validated, as every audit
-- migration before left it: the fingerprints of those migrations read it.
ALTER TABLE team_audit_records VALIDATE CONSTRAINT team_audit_records_action_check;
