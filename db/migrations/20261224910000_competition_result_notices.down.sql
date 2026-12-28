SET LOCAL lock_timeout = '5s';

-- Roll back only once every notice of a published result has settled. Older
-- releases cannot process them.
LOCK TABLE mail_outbox IN ACCESS EXCLUSIVE MODE;
DO $$
BEGIN
    IF EXISTS (SELECT 1 FROM mail_outbox WHERE done_at IS NULL AND kind = 'competition_result_published') THEN
        RAISE EXCEPTION 'refusing to drop pending notices of published results';
    END IF;
END;
$$;

DELETE FROM mail_outbox WHERE kind = 'competition_result_published';
ALTER TABLE mail_outbox DROP CONSTRAINT IF EXISTS mail_outbox_kind_check;
ALTER TABLE mail_outbox ADD CONSTRAINT mail_outbox_kind_check
    CHECK (kind IN ('consent_confirmation', 'certificate_auto_finalized', 'problem_answered', 'problem_reported',
        'task_assigned', 'task_reviewed', 'security_notice', 'guest_items_linked', 'app_role_changed',
        'certificate_revoked', 'competition_entry_added', 'competition_entry_removed',
        'team_meeting_reminder', 'team_meeting_changed', 'team_minutes_published', 'team_task_due_soon',
        'team_task_changed', 'team_poll_opened', 'team_poll_closing', 'team_notice_posted', 'team_weekly_digest',
        'team_status_reminder'));
