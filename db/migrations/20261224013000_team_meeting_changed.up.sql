SET LOCAL lock_timeout = '5s';

-- A meeting called off or moved after its people heard of it is told to them
-- (docs/team-workspace.md "Work notifications"): a team_work_notices row of
-- its own, as a due that moved has. It keeps what they knew before the
-- change: occasion is the start, place the place, cancelled whether they
-- were told it was off.
ALTER TABLE team_work_notices ADD COLUMN IF NOT EXISTS place text NOT NULL DEFAULT '';
ALTER TABLE team_work_notices ADD COLUMN IF NOT EXISTS cancelled boolean NOT NULL DEFAULT false;

-- squawk-ignore ban-drop-constraint -- the wider kind check replaces it in the same transaction; every row there is holds it
ALTER TABLE team_work_notices DROP CONSTRAINT IF EXISTS team_work_notices_kind_check;
-- squawk-ignore constraint-missing-not-valid -- the table keeps two months of notices, a few thousand rows
ALTER TABLE team_work_notices ADD CONSTRAINT team_work_notices_kind_check
    CHECK (kind IN ('team_meeting_reminder', 'team_meeting_changed', 'team_task_due_soon',
        'team_task_changed', 'team_poll_closing', 'team_weekly_digest', 'team_status_reminder'));

-- A meeting may change more than once from the same start.
-- squawk-ignore require-concurrent-index-deletion -- it is made again in the same transaction, over a few thousand rows
DROP INDEX IF EXISTS team_work_notices_once_idx;
-- squawk-ignore require-concurrent-index-creation -- the same few thousand rows; no notice may be queued twice meanwhile
CREATE UNIQUE INDEX IF NOT EXISTS team_work_notices_once_idx
    ON team_work_notices (kind, ref_id, occasion) WHERE kind NOT IN ('team_task_changed', 'team_meeting_changed');

-- NOT VALID (no scan under the ALTER's lock); 20261224014000 validates it.
-- squawk-ignore ban-drop-constraint -- the wider kind check replaces it in the same transaction; every row there is holds it
ALTER TABLE mail_outbox DROP CONSTRAINT IF EXISTS mail_outbox_kind_check;
ALTER TABLE mail_outbox ADD CONSTRAINT mail_outbox_kind_check
    CHECK (kind IN ('consent_confirmation', 'certificate_auto_finalized', 'problem_answered', 'problem_reported',
        'task_assigned', 'task_reviewed', 'security_notice', 'guest_items_linked', 'app_role_changed',
        'certificate_revoked', 'competition_entry_added', 'competition_entry_removed',
        'team_meeting_reminder', 'team_meeting_changed', 'team_minutes_published', 'team_task_due_soon',
        'team_task_changed', 'team_poll_opened', 'team_poll_closing', 'team_notice_posted', 'team_weekly_digest',
        'team_status_reminder')) NOT VALID;
