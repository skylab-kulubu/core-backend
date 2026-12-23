SET LOCAL lock_timeout = '5s';

-- Roll back only once every security notice has settled. Older releases
-- cannot process this kind. Remove its settled ids before restoring their
-- check.
LOCK TABLE mail_outbox IN ACCESS EXCLUSIVE MODE;
DO $$
BEGIN
    IF EXISTS (SELECT 1 FROM mail_outbox WHERE kind = 'security_notice' AND done_at IS NULL) THEN
        RAISE EXCEPTION 'refusing to drop pending account security notices';
    END IF;
END;
$$;

DROP TABLE IF EXISTS account_security_comparison;
DROP TABLE IF EXISTS account_security_addresses;
DROP TABLE IF EXISTS account_security_notices;
DELETE FROM mail_outbox WHERE kind = 'security_notice';
ALTER TABLE mail_outbox DROP CONSTRAINT IF EXISTS mail_outbox_kind_check;
ALTER TABLE mail_outbox ADD CONSTRAINT mail_outbox_kind_check
    CHECK (kind IN ('consent_confirmation', 'certificate_auto_finalized', 'problem_answered', 'problem_reported',
        'task_assigned', 'task_reviewed'));
