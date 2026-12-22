SET LOCAL lock_timeout = '5s';

-- The attendance display links (docs/attendance-display.md): an address that
-- shows an Event's rotating attendance QR on a projector or in OBS without a
-- sign-in. Only the SHA-256 of a link's key is kept. session_id pins a link
-- to a Session, NULL follows the clock; the Session goes with its Event, and
-- a pinned link goes with it rather than start following the clock. Who made
-- or revoked one is forgotten on erasure (no foreign key: the actor is not
-- always a users row).
--
-- A new table: the release before runs on the new schema and never reads it.
CREATE TABLE IF NOT EXISTS attendance_displays (
    id UUID PRIMARY KEY,
    event_id UUID NOT NULL REFERENCES events (id) ON DELETE CASCADE,
    session_id UUID REFERENCES sessions (id) ON DELETE CASCADE,
    label TEXT NOT NULL,
    ttl_seconds INT NOT NULL,
    key_hash BYTEA NOT NULL,
    created_by UUID,
    created_at TIMESTAMPTZ NOT NULL DEFAULT now(),
    last_seen_at TIMESTAMPTZ,
    revoked_by UUID,
    revoked_at TIMESTAMPTZ,
    CONSTRAINT attendance_displays_key_hash_key UNIQUE (key_hash),
    CONSTRAINT attendance_displays_key_hash_check CHECK (octet_length(key_hash) = 32),
    CONSTRAINT attendance_displays_label_check CHECK (char_length(label) BETWEEN 1 AND 80),
    CONSTRAINT attendance_displays_ttl_check CHECK (ttl_seconds BETWEEN 60 AND 180),
    CONSTRAINT attendance_displays_revoked_check CHECK (revoked_at IS NOT NULL OR revoked_by IS NULL)
);

CREATE INDEX IF NOT EXISTS attendance_displays_event_idx ON attendance_displays (event_id, created_at DESC);
CREATE INDEX IF NOT EXISTS attendance_displays_session_idx ON attendance_displays (session_id) WHERE session_id IS NOT NULL;
