SET LOCAL lock_timeout = '5s';

-- Roll back only once every answer has settled. Older releases cannot
-- process this kind. Remove its settled ids before restoring their check.
LOCK TABLE mail_outbox IN ACCESS EXCLUSIVE MODE;
DO $$
BEGIN
    IF EXISTS (SELECT 1 FROM mail_outbox WHERE kind = 'problem_answered' AND done_at IS NULL) THEN
        RAISE EXCEPTION 'refusing to drop pending problem report answers';
    END IF;
END;
$$;

DELETE FROM mail_outbox WHERE kind = 'problem_answered';
ALTER TABLE mail_outbox DROP CONSTRAINT IF EXISTS mail_outbox_kind_check;
ALTER TABLE mail_outbox ADD CONSTRAINT mail_outbox_kind_check
    CHECK (kind IN ('consent_confirmation', 'certificate_auto_finalized'));
