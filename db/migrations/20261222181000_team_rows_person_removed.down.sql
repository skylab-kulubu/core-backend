SET LOCAL lock_timeout = '5s';

-- The release before neither reads nor writes the columns, so a code rollback
-- needs no down.
ALTER TABLE team_task_assignments DROP COLUMN IF EXISTS person_removed_at;
ALTER TABLE team_meeting_attendance DROP COLUMN IF EXISTS person_removed_at;
