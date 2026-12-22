SET LOCAL lock_timeout = '5s';

-- A problem report's answer is mailed to its reporter from the mail outbox.
-- ref_id is the report: the worker reads the answer when it sends, and a
-- changed answer replaces the waiting row (docs/mail-outbox.md).
ALTER TABLE mail_outbox DROP CONSTRAINT IF EXISTS mail_outbox_kind_check;
ALTER TABLE mail_outbox ADD CONSTRAINT mail_outbox_kind_check
    CHECK (kind IN ('consent_confirmation', 'certificate_auto_finalized', 'problem_answered'));
