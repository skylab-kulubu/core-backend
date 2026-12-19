SET LOCAL lock_timeout = '5s';

-- One pending copy per answer change. A correction may be written while
-- its predecessor still waits. Neither identities nor addresses are copied.
CREATE TABLE IF NOT EXISTS problem_report_answer_notices (
    id UUID PRIMARY KEY,
    report_id UUID NOT NULL REFERENCES problem_reports (id) ON DELETE CASCADE,
    revision_at TIMESTAMPTZ NOT NULL,
    answer TEXT NOT NULL CHECK (answer <> ''),
    UNIQUE (report_id, revision_at)
);

ALTER TABLE mail_outbox DROP CONSTRAINT IF EXISTS mail_outbox_kind_check;
ALTER TABLE mail_outbox ADD CONSTRAINT mail_outbox_kind_check
    CHECK (kind IN ('consent_confirmation', 'certificate_auto_finalized', 'problem_answered'));
CREATE UNIQUE INDEX IF NOT EXISTS mail_outbox_problem_answered_key ON mail_outbox (ref_id)
    WHERE kind = 'problem_answered';

-- Finish and the expiry sweep settle through the same statement. A retry
-- keeps the pending text. The outbox itself only knows the notice UUID.
CREATE OR REPLACE FUNCTION public.clear_problem_report_answer_notice() RETURNS trigger
LANGUAGE plpgsql AS $$
BEGIN
    IF OLD.kind = 'problem_answered' AND (TG_OP = 'DELETE' OR NEW.done_at IS NOT NULL) THEN
        DELETE FROM public.problem_report_answer_notices WHERE id = OLD.ref_id;
    END IF;
    RETURN NULL;
END;
$$;

DROP TRIGGER IF EXISTS mail_outbox_clear_problem_answer ON mail_outbox;
CREATE TRIGGER mail_outbox_clear_problem_answer
    AFTER UPDATE OR DELETE ON mail_outbox
    FOR EACH ROW EXECUTE FUNCTION public.clear_problem_report_answer_notice();

-- Recover from a previously disabled trigger. Only waiting revisions may
-- retain text or delay delivery of a correction.
DELETE FROM problem_report_answer_notices n
WHERE NOT EXISTS (
    SELECT 1 FROM mail_outbox m
    WHERE m.kind = 'problem_answered' AND m.ref_id = n.id AND m.done_at IS NULL
);
