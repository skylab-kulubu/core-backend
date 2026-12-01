SET LOCAL lock_timeout = '5s';

-- Refuses while an attendance row, a change or a notice is kept, or a
-- meeting is open or closed: dropping them would lose the Teams'
-- attendance. The release before neither reads nor writes them, so a code
-- rollback needs no down.
LOCK TABLE team_meetings, team_meeting_attendance, team_meeting_attendance_changes, team_absence_notices IN ACCESS EXCLUSIVE MODE;

DO $$
BEGIN
    IF EXISTS (SELECT 1 FROM team_meeting_attendance) OR EXISTS (SELECT 1 FROM team_meeting_attendance_changes)
        OR EXISTS (SELECT 1 FROM team_absence_notices) OR EXISTS (SELECT 1 FROM team_meetings WHERE status IN ('open', 'closed')) THEN
        RAISE EXCEPTION 'refusing to drop the team meetings'' attendance while it holds rows';
    END IF;
END
$$;

DROP TABLE IF EXISTS team_checkin_failures;
DROP TABLE IF EXISTS team_absence_notices;
DROP TABLE IF EXISTS team_meeting_attendance_changes;
DROP TABLE IF EXISTS team_meeting_attendance;
DROP INDEX IF EXISTS team_meetings_open_idx;
ALTER TABLE team_meetings DROP CONSTRAINT IF EXISTS team_meetings_attendance_check;
ALTER TABLE team_meetings DROP COLUMN IF EXISTS code_secret;
ALTER TABLE team_meetings DROP COLUMN IF EXISTS closed_by;
ALTER TABLE team_meetings DROP COLUMN IF EXISTS closed_at;
ALTER TABLE team_meetings DROP COLUMN IF EXISTS opened_by;
ALTER TABLE team_meetings DROP COLUMN IF EXISTS opened_at;
