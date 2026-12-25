SET LOCAL lock_timeout = '5s';

-- 20261226100000 widened these checks NOT VALID. Validating them here, after
-- it has committed, scans the tables while they are still read and written
-- (SHARE UPDATE EXCLUSIVE).
ALTER TABLE mail_outbox VALIDATE CONSTRAINT mail_outbox_kind_check;
ALTER TABLE team_audit_records VALIDATE CONSTRAINT team_audit_records_action_check;
ALTER TABLE team_audit_records VALIDATE CONSTRAINT team_audit_records_group_id_check;
ALTER TABLE team_audit_records VALIDATE CONSTRAINT team_audit_records_group_path_check;
