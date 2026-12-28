SET LOCAL lock_timeout = '5s';

-- Roll back only once every notice of these kinds has settled. Older releases
-- cannot process them. Remove their settled ids before restoring the check.
LOCK TABLE mail_outbox IN ACCESS EXCLUSIVE MODE;
DO $$
BEGIN
    IF EXISTS (SELECT 1 FROM mail_outbox WHERE done_at IS NULL AND kind IN ('guest_items_linked', 'app_role_changed',
        'certificate_revoked', 'competition_entry_added', 'competition_entry_removed')) THEN
        RAISE EXCEPTION 'refusing to drop pending record notices';
    END IF;
END;
$$;

DELETE FROM mail_outbox WHERE kind IN ('guest_items_linked', 'app_role_changed',
    'certificate_revoked', 'competition_entry_added', 'competition_entry_removed');
ALTER TABLE mail_outbox DROP CONSTRAINT IF EXISTS mail_outbox_kind_check;
ALTER TABLE mail_outbox ADD CONSTRAINT mail_outbox_kind_check
    CHECK (kind IN ('consent_confirmation', 'certificate_auto_finalized', 'problem_answered', 'problem_reported',
        'task_assigned', 'task_reviewed', 'security_notice'));
