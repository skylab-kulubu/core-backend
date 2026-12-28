SET LOCAL lock_timeout = '5s';

-- What a Team's people are told of its work (docs/team-workspace.md "Work
-- notifications"). mail_outbox sends each notice; those due at a time
-- must go once whichever core queues them, so each of them is a row here
-- first: what it is about (ref_id), and the time it stands for
-- (occasion): the meeting's start, the poll's close, the person's due, the
-- week's Monday, the day of a status reminder. A due that moved
-- (team_task_changed) is a row of its own, its occasion the due before.
-- Ids and times only; the workspace job deletes a row two months later.
CREATE TABLE IF NOT EXISTS team_work_notices (
    id         uuid PRIMARY KEY,
    kind       text NOT NULL,
    ref_id     uuid NOT NULL,
    occasion   timestamptz NOT NULL,
    created_at timestamptz NOT NULL DEFAULT now(),
    CONSTRAINT team_work_notices_kind_check CHECK (kind IN ('team_meeting_reminder', 'team_task_due_soon',
        'team_task_changed', 'team_poll_closing', 'team_weekly_digest', 'team_status_reminder'))
);

-- One notice of a kind for a thing and a time; a due may move away from the
-- same day more than once.
CREATE UNIQUE INDEX IF NOT EXISTS team_work_notices_once_idx
    ON team_work_notices (kind, ref_id, occasion) WHERE kind <> 'team_task_changed';
CREATE INDEX IF NOT EXISTS team_work_notices_ref_idx ON team_work_notices (ref_id, kind);
CREATE INDEX IF NOT EXISTS team_work_notices_created_idx ON team_work_notices (created_at);

-- The nine kinds come at once so that this check is rewritten once. Every
-- row there is holds the wider check: it is NOT VALID (no scan under the
-- ALTER's lock) and 20261224012000 validates it.
-- squawk-ignore ban-drop-constraint -- the wider kind check replaces it in the same transaction; every row there is holds it
ALTER TABLE mail_outbox DROP CONSTRAINT IF EXISTS mail_outbox_kind_check;
ALTER TABLE mail_outbox ADD CONSTRAINT mail_outbox_kind_check
    CHECK (kind IN ('consent_confirmation', 'certificate_auto_finalized', 'problem_answered', 'problem_reported',
        'task_assigned', 'task_reviewed', 'security_notice', 'guest_items_linked', 'app_role_changed',
        'certificate_revoked', 'competition_entry_added', 'competition_entry_removed',
        'team_meeting_reminder', 'team_minutes_published', 'team_task_due_soon', 'team_task_changed',
        'team_poll_opened', 'team_poll_closing', 'team_notice_posted', 'team_weekly_digest',
        'team_status_reminder')) NOT VALID;
