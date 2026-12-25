-- When the retention sweep took the person off a team meeting's attendance
-- row or a team task's assignment (docs/team-workspace.md "Retention and
-- erasure"). Without a person the two were told apart from nothing: null here
-- means the account was erased.
--
-- Expand only: the release before this one neither reads nor writes it.
SET LOCAL lock_timeout = '5s';

ALTER TABLE team_meeting_attendance ADD COLUMN IF NOT EXISTS person_removed_at TIMESTAMPTZ;
ALTER TABLE team_task_assignments ADD COLUMN IF NOT EXISTS person_removed_at TIMESTAMPTZ;
