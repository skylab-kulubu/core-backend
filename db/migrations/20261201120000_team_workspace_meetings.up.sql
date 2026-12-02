SET LOCAL lock_timeout = '5s';

-- The team workspace's meetings (docs/team-workspace.md; ADR taslağı 0096
-- karar 1-3): a Team's weekly meeting series and its meetings, each with a
-- scope of Groups. A team meeting is no Event: nothing here refers to the
-- Event, Session, Ticket, Check-in or door tables, and none of them refers
-- here. A Team is named by its Keycloak Group id (team_group_id), never by
-- its code, so a rename or a move keeps its records; a scope is the
-- record's Groups (the Team itself or Sub-teams under it), none meaning the
-- whole Team.
--
-- Ids only: who created, changed, cancelled or archived a row is an
-- account's id, cleared by account erasure; no name or address is kept.
-- Times are UTC; a series' day and time are Europe/Istanbul's.
--
-- The release before neither reads nor writes these tables.
CREATE TABLE IF NOT EXISTS team_meeting_series (
    id               UUID        PRIMARY KEY,
    team_group_id    UUID        NOT NULL,
    title            TEXT        NOT NULL,
    weekday          SMALLINT    NOT NULL,
    start_time       TIME        NOT NULL,
    duration_minutes INTEGER     NOT NULL,
    location         TEXT        NOT NULL DEFAULT '',
    online_url       TEXT        NOT NULL DEFAULT '',
    starts_on        DATE        NOT NULL,
    ends_on          DATE,
    leaders_included BOOLEAN     NOT NULL DEFAULT true,
    created_by       UUID,
    created_at       TIMESTAMPTZ NOT NULL DEFAULT now(),
    updated_by       UUID,
    updated_at       TIMESTAMPTZ NOT NULL DEFAULT now(),
    archived_at      TIMESTAMPTZ,
    archived_by      UUID,
    CONSTRAINT team_meeting_series_weekday_check CHECK (weekday BETWEEN 1 AND 7),
    CONSTRAINT team_meeting_series_duration_check CHECK (duration_minutes BETWEEN 5 AND 720),
    CONSTRAINT team_meeting_series_title_check CHECK (char_length(title) BETWEEN 1 AND 120),
    CONSTRAINT team_meeting_series_text_check CHECK (char_length(location) <= 200 AND char_length(online_url) <= 500),
    CONSTRAINT team_meeting_series_ends_check CHECK (ends_on IS NULL OR ends_on >= starts_on)
);
COMMENT ON TABLE team_meeting_series IS
    'A Team''s weekly meeting series (docs/team-workspace.md): its day and time are Europe/Istanbul''s; ends_on NULL runs to the active Season''s end.';
CREATE INDEX IF NOT EXISTS team_meeting_series_team_idx ON team_meeting_series (team_group_id) WHERE archived_at IS NULL;

CREATE TABLE IF NOT EXISTS team_meeting_series_scope (
    series_id UUID NOT NULL REFERENCES team_meeting_series (id) ON DELETE CASCADE,
    group_id  UUID NOT NULL,
    PRIMARY KEY (series_id, group_id)
);
COMMENT ON TABLE team_meeting_series_scope IS
    'The Groups a series is for (Sub-teams of its Team); none: the whole Team.';

CREATE TABLE IF NOT EXISTS team_meetings (
    id                 UUID        PRIMARY KEY,
    team_group_id      UUID        NOT NULL,
    series_id          UUID        REFERENCES team_meeting_series (id) ON DELETE SET NULL,
    occurrence_date    DATE,
    season_id          UUID        REFERENCES seasons (id) ON DELETE SET NULL,
    title              TEXT        NOT NULL,
    starts_at          TIMESTAMPTZ NOT NULL,
    ends_at            TIMESTAMPTZ NOT NULL,
    location           TEXT        NOT NULL DEFAULT '',
    online_url         TEXT        NOT NULL DEFAULT '',
    agenda             TEXT        NOT NULL DEFAULT '',
    status             TEXT        NOT NULL DEFAULT 'scheduled',
    late_after_minutes INTEGER     NOT NULL DEFAULT 10,
    leaders_included   BOOLEAN     NOT NULL DEFAULT true,
    detached           BOOLEAN     NOT NULL DEFAULT false,
    created_by         UUID,
    created_at         TIMESTAMPTZ NOT NULL DEFAULT now(),
    updated_by         UUID,
    updated_at         TIMESTAMPTZ NOT NULL DEFAULT now(),
    cancelled_at       TIMESTAMPTZ,
    cancelled_by       UUID,
    archived_at        TIMESTAMPTZ,
    archived_by        UUID,
    CONSTRAINT team_meetings_status_check CHECK (status IN ('scheduled', 'open', 'closed', 'cancelled')),
    CONSTRAINT team_meetings_time_check CHECK (ends_at > starts_at),
    CONSTRAINT team_meetings_late_check CHECK (late_after_minutes BETWEEN 0 AND 240),
    CONSTRAINT team_meetings_title_check CHECK (char_length(title) BETWEEN 1 AND 120),
    CONSTRAINT team_meetings_text_check CHECK (char_length(location) <= 200 AND char_length(online_url) <= 500 AND char_length(agenda) <= 10000),
    CONSTRAINT team_meetings_occurrence_check CHECK (occurrence_date IS NULL OR series_id IS NOT NULL),
    CONSTRAINT team_meetings_cancelled_check CHECK ((status = 'cancelled') = (cancelled_at IS NOT NULL))
);
COMMENT ON TABLE team_meetings IS
    'A Team''s meeting (docs/team-workspace.md): one of a series (series_id, occurrence_date: its Istanbul day) or on its own. No Event.';
COMMENT ON COLUMN team_meetings.detached IS
    'Changed on its own (moved, edited or cancelled): a change of its series no longer reaches it.';
COMMENT ON COLUMN team_meetings.late_after_minutes IS
    'Minutes after the start past which a check-in is late: the Team''s setting when the meeting was made.';
-- One meeting per series and Istanbul day: the series job inserts again
-- harmlessly, and a day cancelled on its own is never made again.
CREATE UNIQUE INDEX IF NOT EXISTS team_meetings_occurrence_idx ON team_meetings (series_id, occurrence_date) WHERE series_id IS NOT NULL;
CREATE INDEX IF NOT EXISTS team_meetings_team_starts_idx ON team_meetings (team_group_id, starts_at);
CREATE INDEX IF NOT EXISTS team_meetings_starts_idx ON team_meetings (starts_at) WHERE archived_at IS NULL AND status IN ('scheduled', 'open');

CREATE TABLE IF NOT EXISTS team_meeting_scope (
    meeting_id UUID NOT NULL REFERENCES team_meetings (id) ON DELETE CASCADE,
    group_id   UUID NOT NULL,
    PRIMARY KEY (meeting_id, group_id)
);
COMMENT ON TABLE team_meeting_scope IS
    'The Groups a meeting is for (Sub-teams of its Team); none: the whole Team.';
