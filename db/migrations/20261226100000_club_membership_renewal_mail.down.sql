SET LOCAL lock_timeout = '5s';

-- Roll back only once every renewal mail has settled. Older releases cannot
-- process them.
LOCK TABLE mail_outbox IN ACCESS EXCLUSIVE MODE;
DO $$
BEGIN
    IF EXISTS (SELECT 1 FROM mail_outbox WHERE done_at IS NULL AND kind = 'club_membership_renewal') THEN
        RAISE EXCEPTION 'refusing to drop pending club membership renewal mails';
    END IF;
END;
$$;

DELETE FROM mail_outbox WHERE kind = 'club_membership_renewal';
ALTER TABLE mail_outbox DROP CONSTRAINT IF EXISTS mail_outbox_kind_check;
ALTER TABLE mail_outbox ADD CONSTRAINT mail_outbox_kind_check
    CHECK (kind IN ('consent_confirmation', 'certificate_auto_finalized', 'problem_answered', 'problem_reported',
        'task_assigned', 'task_reviewed', 'security_notice', 'guest_items_linked', 'app_role_changed',
        'certificate_revoked', 'competition_entry_added', 'competition_entry_removed',
        'team_meeting_reminder', 'team_meeting_changed', 'team_minutes_published', 'team_task_due_soon',
        'team_task_changed', 'team_poll_opened', 'team_poll_closing', 'team_notice_posted', 'team_weekly_digest',
        'team_status_reminder', 'competition_result_published',
        'club_membership_recorded', 'club_membership_cancelled'));

-- Whom the mail went to and when stay: without them a later release would mail
-- the same people again. The audit checks stay wide, as rows of the new action
-- may be there.
