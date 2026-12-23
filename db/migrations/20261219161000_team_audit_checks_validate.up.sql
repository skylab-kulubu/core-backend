SET LOCAL lock_timeout = '5s';

-- 20261219160000 widened these checks NOT VALID. Validating them here, after
-- it has committed, scans the audit record while it is still read and
-- written (SHARE UPDATE EXCLUSIVE). The checks end validated, as every audit
-- migration before left them: the fingerprints of those migrations read it.
ALTER TABLE team_audit_records VALIDATE CONSTRAINT team_audit_records_action_check;
ALTER TABLE team_audit_records VALIDATE CONSTRAINT team_audit_records_actor_basis_check;
ALTER TABLE team_audit_records VALIDATE CONSTRAINT team_audit_records_group_id_check;
ALTER TABLE team_audit_records VALIDATE CONSTRAINT team_audit_records_group_path_check;
