SET LOCAL lock_timeout = '5s';

-- Roll back only once every team notice has settled. Older releases cannot
-- process this kind. Remove its settled ids before restoring their check.
LOCK TABLE mail_outbox IN ACCESS EXCLUSIVE MODE;
DO $$
BEGIN
    IF EXISTS (SELECT 1 FROM mail_outbox WHERE kind = 'problem_reported' AND done_at IS NULL) THEN
        RAISE EXCEPTION 'refusing to drop pending problem report team notices';
    END IF;
END;
$$;

DROP TABLE IF EXISTS problem_report_team_notices;
DELETE FROM mail_outbox WHERE kind = 'problem_reported';
ALTER TABLE mail_outbox DROP CONSTRAINT IF EXISTS mail_outbox_kind_check;
ALTER TABLE mail_outbox ADD CONSTRAINT mail_outbox_kind_check
    CHECK (kind IN ('consent_confirmation', 'certificate_auto_finalized', 'problem_answered'));
