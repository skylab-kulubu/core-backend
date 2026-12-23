SET LOCAL lock_timeout = '5s';

-- Roll back only once every notice of a changed meeting has settled. Older
-- releases cannot process them.
LOCK TABLE mail_outbox IN ACCESS EXCLUSIVE MODE;
DO $$
BEGIN
    IF EXISTS (SELECT 1 FROM mail_outbox WHERE done_at IS NULL AND kind = 'team_meeting_changed') THEN
        RAISE EXCEPTION 'refusing to drop pending notices of changed meetings';
    END IF;
END;
$$;

DELETE FROM mail_outbox WHERE kind = 'team_meeting_changed';
ALTER TABLE mail_outbox DROP CONSTRAINT IF EXISTS mail_outbox_kind_check;
ALTER TABLE mail_outbox ADD CONSTRAINT mail_outbox_kind_check
    CHECK (kind IN ('consent_confirmation', 'certificate_auto_finalized', 'problem_answered', 'problem_reported',
        'task_assigned', 'task_reviewed', 'security_notice', 'guest_items_linked', 'app_role_changed',
        'certificate_revoked', 'competition_entry_added', 'competition_entry_removed',
        'team_meeting_reminder', 'team_minutes_published', 'team_task_due_soon', 'team_task_changed',
        'team_poll_opened', 'team_poll_closing', 'team_notice_posted', 'team_weekly_digest',
        'team_status_reminder'));

DELETE FROM team_work_notices WHERE kind = 'team_meeting_changed';
ALTER TABLE team_work_notices DROP CONSTRAINT IF EXISTS team_work_notices_kind_check;
ALTER TABLE team_work_notices ADD CONSTRAINT team_work_notices_kind_check
    CHECK (kind IN ('team_meeting_reminder', 'team_task_due_soon',
        'team_task_changed', 'team_poll_closing', 'team_weekly_digest', 'team_status_reminder'));
DROP INDEX IF EXISTS team_work_notices_once_idx;
CREATE UNIQUE INDEX IF NOT EXISTS team_work_notices_once_idx
    ON team_work_notices (kind, ref_id, occasion) WHERE kind <> 'team_task_changed';
ALTER TABLE team_work_notices DROP COLUMN IF EXISTS place;
ALTER TABLE team_work_notices DROP COLUMN IF EXISTS cancelled;
