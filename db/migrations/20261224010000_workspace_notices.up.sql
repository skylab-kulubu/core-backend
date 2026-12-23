-- A Team's notices (docs/team-workspace.md "Notices"): a short text its
-- Leader leaves in the workspace, pinned for a while when they want it on
-- top. An archived one goes a year later.
--
-- Expand only: the release before this one neither reads nor writes them.
SET LOCAL lock_timeout = '5s';

CREATE TABLE IF NOT EXISTS team_notices (
    id            UUID        PRIMARY KEY,
    team_group_id UUID        NOT NULL,
    body          TEXT        NOT NULL,
    pinned_until  TIMESTAMPTZ,
    created_by    UUID,
    created_at    TIMESTAMPTZ NOT NULL DEFAULT now(),
    updated_by    UUID,
    updated_at    TIMESTAMPTZ NOT NULL DEFAULT now(),
    archived_at   TIMESTAMPTZ,
    archived_by   UUID,
    CONSTRAINT team_notices_body_check CHECK (char_length(body) BETWEEN 1 AND 1000)
);
COMMENT ON TABLE team_notices IS
    'A Team''s notice (docs/team-workspace.md): read by its scope in the workspace, never outside.';
COMMENT ON COLUMN team_notices.team_group_id IS
    'The top Team''s Keycloak Group id: a renamed or moved Team keeps its notices.';
COMMENT ON COLUMN team_notices.pinned_until IS
    'The notice comes first until then; null: not pinned.';
COMMENT ON COLUMN team_notices.created_by IS
    'Who wrote it; null once their account is erased.';
CREATE INDEX IF NOT EXISTS team_notices_team_idx ON team_notices (team_group_id, created_at DESC);
CREATE INDEX IF NOT EXISTS team_notices_archived_idx ON team_notices (archived_at) WHERE archived_at IS NOT NULL;

CREATE TABLE IF NOT EXISTS team_notice_scope (
    notice_id UUID NOT NULL REFERENCES team_notices (id) ON DELETE CASCADE,
    group_id  UUID NOT NULL,
    PRIMARY KEY (notice_id, group_id)
);
COMMENT ON TABLE team_notice_scope IS
    'The Groups a notice is for (Sub-teams of its Team); none: the whole Team.';
