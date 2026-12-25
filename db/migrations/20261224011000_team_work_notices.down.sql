SET LOCAL lock_timeout = '5s';

-- Roll back only once every notice of these kinds has settled. Older releases
-- cannot process them. Remove their settled ids before restoring the check.
LOCK TABLE mail_outbox IN ACCESS EXCLUSIVE MODE;
DO $$
BEGIN
    IF EXISTS (SELECT 1 FROM mail_outbox WHERE done_at IS NULL AND kind IN ('team_meeting_reminder', 'team_minutes_published',
        'team_task_due_soon', 'team_task_changed', 'team_poll_opened', 'team_poll_closing', 'team_notice_posted',
        'team_weekly_digest', 'team_status_reminder')) THEN
        RAISE EXCEPTION 'refusing to drop pending team work notices';
    END IF;
END;
$$;

DELETE FROM mail_outbox WHERE kind IN ('team_meeting_reminder', 'team_minutes_published', 'team_task_due_soon',
    'team_task_changed', 'team_poll_opened', 'team_poll_closing', 'team_notice_posted', 'team_weekly_digest', 'team_status_reminder');
ALTER TABLE mail_outbox DROP CONSTRAINT IF EXISTS mail_outbox_kind_check;
ALTER TABLE mail_outbox ADD CONSTRAINT mail_outbox_kind_check
    CHECK (kind IN ('consent_confirmation', 'certificate_auto_finalized', 'problem_answered', 'problem_reported',
        'task_assigned', 'task_reviewed', 'security_notice', 'guest_items_linked', 'app_role_changed',
        'certificate_revoked', 'competition_entry_added', 'competition_entry_removed'));

DROP TABLE IF EXISTS team_work_notices;
