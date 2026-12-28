SET LOCAL lock_timeout = '5s';

-- What a Team's Leader writes of how the Team stands (docs/team-workspace.md
-- "Team status"): on track, at risk or off track with a note, in the Season
-- it was written in. An update is never changed; a newer one follows it.
--
-- A Team is its Keycloak Group id, the writer their account id: no name.
-- Account erasure empties written_by; the retention sweep deletes an update
-- three years after it (team_status_updates_age).
--
-- The release before neither reads nor writes the table.
CREATE TABLE IF NOT EXISTS team_status_updates (
    id            UUID        PRIMARY KEY,
    team_group_id UUID        NOT NULL,
    season_id     UUID        REFERENCES seasons (id) ON DELETE SET NULL,
    status        TEXT        NOT NULL,
    note          TEXT        NOT NULL DEFAULT '',
    written_by    UUID,
    written_at    TIMESTAMPTZ NOT NULL,
    CONSTRAINT team_status_updates_status_check CHECK (status IN ('on_track', 'at_risk', 'off_track')),
    CONSTRAINT team_status_updates_note_check CHECK (char_length(note) <= 2000)
);
COMMENT ON TABLE team_status_updates IS
    'How a Team stands, as its Leader wrote it (docs/team-workspace.md "Team status"): never changed, deleted three years on.';
CREATE INDEX IF NOT EXISTS team_status_updates_team_idx ON team_status_updates (team_group_id, written_at DESC, id);
