SET LOCAL lock_timeout = '5s';

-- A team meeting's attendance (docs/team-workspace.md "Attendance"; ADR
-- 0096 karar 4): the meeting's opening and closing, its code's secret, one
-- row per person with their status, the history of the changes a manager
-- made, the members' absence notices, and the wrong code attempts that
-- the check-in counts.
--
-- code_secret derives the six-digit code of each 30-second slot (HMAC);
-- no code is stored. A person is their account id (user_id), no name or
-- address; account erasure and the retention sweep empty it, and the
-- row stays as a count (karar 15). No table refers to the Event, Session,
-- Ticket or Check-in tables.
--
-- The release before neither reads nor writes the new columns and tables.
ALTER TABLE team_meetings ADD COLUMN IF NOT EXISTS opened_at TIMESTAMPTZ;
ALTER TABLE team_meetings ADD COLUMN IF NOT EXISTS opened_by UUID;
ALTER TABLE team_meetings ADD COLUMN IF NOT EXISTS closed_at TIMESTAMPTZ;
ALTER TABLE team_meetings ADD COLUMN IF NOT EXISTS closed_by UUID;
ALTER TABLE team_meetings ADD COLUMN IF NOT EXISTS code_secret BYTEA;
ALTER TABLE team_meetings DROP CONSTRAINT IF EXISTS team_meetings_attendance_check;
ALTER TABLE team_meetings ADD CONSTRAINT team_meetings_attendance_check CHECK (
    (status NOT IN ('open', 'closed') OR (opened_at IS NOT NULL AND code_secret IS NOT NULL))
    AND ((status = 'closed') = (closed_at IS NOT NULL))
);
COMMENT ON COLUMN team_meetings.code_secret IS
    'The secret the attendance code of each 30-second slot is derived from (HMAC-SHA256); set when the attendance opens. No code is stored.';
COMMENT ON COLUMN team_meetings.closed_by IS
    'Who closed the attendance; NULL for the job''s close at the end + 2 hours.';
CREATE INDEX IF NOT EXISTS team_meetings_open_idx ON team_meetings (ends_at) WHERE status = 'open';

CREATE TABLE IF NOT EXISTS team_meeting_attendance (
    id         UUID        PRIMARY KEY,
    meeting_id UUID        NOT NULL REFERENCES team_meetings (id) ON DELETE CASCADE,
    user_id    UUID,
    status     TEXT        NOT NULL,
    source     TEXT        NOT NULL,
    marked_by  UUID,
    marked_at  TIMESTAMPTZ NOT NULL,
    CONSTRAINT team_meeting_attendance_status_check CHECK (status IN ('present', 'late', 'excused', 'absent')),
    CONSTRAINT team_meeting_attendance_source_check CHECK (source IN ('code', 'qr', 'manual', 'notice', 'close', 'import'))
);
COMMENT ON TABLE team_meeting_attendance IS
    'A team meeting''s attendance, one row per person (docs/team-workspace.md): user_id empties when the person is erased or two Seasons after the meeting''s, the row stays as a count.';
-- One row per person and meeting while the person is named.
CREATE UNIQUE INDEX IF NOT EXISTS team_meeting_attendance_person_idx ON team_meeting_attendance (meeting_id, user_id) WHERE user_id IS NOT NULL;
CREATE INDEX IF NOT EXISTS team_meeting_attendance_user_idx ON team_meeting_attendance (user_id) WHERE user_id IS NOT NULL;

CREATE TABLE IF NOT EXISTS team_meeting_attendance_changes (
    id         UUID        PRIMARY KEY,
    meeting_id UUID        NOT NULL REFERENCES team_meetings (id) ON DELETE CASCADE,
    user_id    UUID,
    old_status TEXT,
    new_status TEXT        NOT NULL,
    changed_by UUID,
    basis      TEXT        NOT NULL,
    changed_at TIMESTAMPTZ NOT NULL,
    CONSTRAINT team_meeting_attendance_changes_status_check CHECK (
        (old_status IS NULL OR old_status IN ('present', 'late', 'excused', 'absent'))
        AND new_status IN ('present', 'late', 'excused', 'absent')),
    CONSTRAINT team_meeting_attendance_changes_basis_check CHECK (basis IN ('leader', 'privileged'))
);
COMMENT ON TABLE team_meeting_attendance_changes IS
    'Who changed a team meeting''s attendance row by hand, when, from what to what (docs/team-workspace.md); deleted a year on.';
CREATE INDEX IF NOT EXISTS team_meeting_attendance_changes_meeting_idx ON team_meeting_attendance_changes (meeting_id, changed_at);
CREATE INDEX IF NOT EXISTS team_meeting_attendance_changes_at_idx ON team_meeting_attendance_changes (changed_at);

CREATE TABLE IF NOT EXISTS team_absence_notices (
    meeting_id UUID        NOT NULL REFERENCES team_meetings (id) ON DELETE CASCADE,
    user_id    UUID        NOT NULL,
    note       TEXT        NOT NULL DEFAULT '',
    created_at TIMESTAMPTZ NOT NULL,
    updated_at TIMESTAMPTZ NOT NULL,
    PRIMARY KEY (meeting_id, user_id),
    CONSTRAINT team_absence_notices_note_check CHECK (char_length(note) <= 200)
);
COMMENT ON TABLE team_absence_notices IS
    'A member''s "Katılamayacağım" before a team meeting (docs/team-workspace.md); deleted 30 days after the meeting.';
CREATE INDEX IF NOT EXISTS team_absence_notices_user_idx ON team_absence_notices (user_id);

-- The wrong codes a person entered: the check-in allows five in ten
-- minutes. The job deletes the rows an hour old.
CREATE TABLE IF NOT EXISTS team_checkin_failures (
    user_id   UUID        NOT NULL,
    failed_at TIMESTAMPTZ NOT NULL
);
CREATE INDEX IF NOT EXISTS team_checkin_failures_user_idx ON team_checkin_failures (user_id, failed_at);
