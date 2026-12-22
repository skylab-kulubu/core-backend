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
    corrected_at TIMESTAMPTZ,
    corrected_by UUID,
    chair_id     UUID,
    CONSTRAINT team_meeting_minutes_notes_check CHECK (char_length(notes) <= 20000),
    CONSTRAINT team_meeting_minutes_decisions_check CHECK (cardinality(decisions) <= 50 AND array_position(decisions, NULL) IS NULL),
    CONSTRAINT team_meeting_minutes_version_check CHECK (version >= 1),
    CONSTRAINT team_meeting_minutes_corrected_check CHECK (corrected_at IS NULL OR published_at IS NOT NULL)
);
COMMENT ON TABLE team_meeting_minutes IS
    'A team meeting''s minutes (docs/team-workspace.md): its managers'' alone until published_at, its scope''s after.';
COMMENT ON COLUMN team_meeting_minutes.version IS
    'Raised by every write and by the publication; both name the version they read, so nobody undoes or publishes a text they have not seen.';
COMMENT ON COLUMN team_meeting_minutes.corrected_at IS
    'The last change of the text after its publication, with corrected_by.';
COMMENT ON COLUMN team_meeting_minutes.chair_id IS
    'Who chaired the meeting, when its managers say so.';

-- A repeated request (Idempotency-Key) makes no second action item.
CREATE TABLE IF NOT EXISTS team_action_item_requests (
    meeting_id   UUID        NOT NULL REFERENCES team_meetings (id) ON DELETE CASCADE,
    user_id      UUID        NOT NULL,
    request_hash TEXT        NOT NULL,
    body_hash    TEXT        NOT NULL,
    task_id      UUID        NOT NULL,
    created_at   TIMESTAMPTZ NOT NULL DEFAULT now(),
    PRIMARY KEY (meeting_id, user_id, request_hash),
    CONSTRAINT team_action_item_requests_hash_check CHECK (request_hash ~ '^[0-9a-f]{64}$' AND body_hash ~ '^[0-9a-f]{64}$')
);
COMMENT ON TABLE team_action_item_requests IS
    'The action item a request made: the SHA-256 of its Idempotency-Key and of its body, by meeting and requester, kept 30 days. No foreign key to team_tasks: a task is archived, never deleted.';
