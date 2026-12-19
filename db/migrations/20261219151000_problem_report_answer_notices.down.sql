SET LOCAL lock_timeout = '5s';

-- Roll back only once every answer has settled. Older releases cannot
-- process this kind. Remove its settled ids before restoring their check.
LOCK TABLE mail_outbox IN ACCESS EXCLUSIVE MODE;
DO $$
BEGIN
    IF EXISTS (SELECT 1 FROM mail_outbox WHERE kind = 'problem_answered' AND done_at IS NULL) THEN
        RAISE EXCEPTION 'refusing to drop pending problem report answers';
    END IF;
    IF to_regclass('public.problem_report_answer_notices') IS NOT NULL THEN
        LOCK TABLE problem_report_answer_notices IN ACCESS EXCLUSIVE MODE;
        IF EXISTS (SELECT 1 FROM problem_report_answer_notices) THEN
            RAISE EXCEPTION 'refusing to drop pending problem report answers';
        END IF;
    END IF;
END;
$$;

DROP TRIGGER IF EXISTS mail_outbox_clear_problem_answer ON mail_outbox;
DROP FUNCTION IF EXISTS public.clear_problem_report_answer_notice();
DROP TABLE IF EXISTS problem_report_answer_notices;
DELETE FROM mail_outbox WHERE kind = 'problem_answered';
DROP INDEX IF EXISTS mail_outbox_problem_answered_key;
ALTER TABLE mail_outbox DROP CONSTRAINT IF EXISTS mail_outbox_kind_check;
ALTER TABLE mail_outbox ADD CONSTRAINT mail_outbox_kind_check
    CHECK (kind IN ('consent_confirmation', 'certificate_auto_finalized'));
