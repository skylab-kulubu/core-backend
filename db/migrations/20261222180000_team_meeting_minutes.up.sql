-- A team meeting's minutes (docs/team-workspace.md "Minutes"): the notes and
-- the decisions its managers write once it has begun, read by its scope once
-- they are published. Who came is the attendance's; an action item is a task
-- (team_tasks.source_meeting_id), so neither is kept here.
--
-- Expand only: the release before this one neither reads nor writes it.
SET LOCAL lock_timeout = '5s';

CREATE TABLE IF NOT EXISTS team_meeting_minutes (
    meeting_id   UUID        PRIMARY KEY REFERENCES team_meetings (id) ON DELETE CASCADE,
    notes        TEXT        NOT NULL DEFAULT '',
    decisions    TEXT[]      NOT NULL DEFAULT '{}',
    version      INTEGER     NOT NULL DEFAULT 1,
    created_by   UUID,
    created_at   TIMESTAMPTZ NOT NULL DEFAULT now(),
    updated_by   UUID,
    updated_at   TIMESTAMPTZ NOT NULL DEFAULT now(),
    published_at TIMESTAMPTZ,
    published_by UUID,
    CONSTRAINT team_meeting_minutes_notes_check CHECK (char_length(notes) <= 20000),
    CONSTRAINT team_meeting_minutes_decisions_check CHECK (cardinality(decisions) <= 50 AND array_position(decisions, NULL) IS NULL),
    CONSTRAINT team_meeting_minutes_version_check CHECK (version >= 1)
);
COMMENT ON TABLE team_meeting_minutes IS
    'A team meeting''s minutes (docs/team-workspace.md): its managers'' alone until published_at, its scope''s after.';
COMMENT ON COLUMN team_meeting_minutes.version IS
    'Raised by every write; a write names the version it read, so two writers never undo each other.';
