SET LOCAL lock_timeout = '5s';

-- Another Team's site (docs/news-workflow.md "Another Team's site"): a
-- version that targets a site its owner Team may not choose by itself asks
-- that site's Team. A row is one site asked for one version: a later version
-- asks again. YK approves a version only with the sites that said yes.
--
-- A version's content and YK's terms never change (news_versions_frozen),
-- so the answer, and the site's Leader taking an approved version waiting
-- for its time off their site (removed, also for a site that was not asked),
-- are rows of their own.
--
-- The release before neither reads nor writes the table; its versions ask
-- for no other Team's site. A code rollback looks at the waiting and removed
-- rows first (the down's comment).
CREATE TABLE IF NOT EXISTS news_surface_requests (
    news_id       UUID        NOT NULL,
    version_id    UUID        NOT NULL,
    -- The register's key (config/news-surfaces.json).
    surface       TEXT        NOT NULL,
    state         TEXT        NOT NULL DEFAULT 'waiting',
    -- The site's Team when it was asked (its Keycloak Group id).
    team_group_id UUID,
    asked_at      TIMESTAMPTZ NOT NULL,
    decided_by    UUID,
    decided_at    TIMESTAMPTZ,
    note          TEXT,
    PRIMARY KEY (version_id, surface),
    CONSTRAINT news_surface_requests_version_fk FOREIGN KEY (news_id, version_id)
        REFERENCES news_versions (news_id, id) ON DELETE CASCADE,
    CONSTRAINT news_surface_requests_state_check CHECK (state IN ('waiting', 'accepted', 'declined', 'dropped', 'removed')),
    CONSTRAINT news_surface_requests_decided_check CHECK ((state = 'waiting') = (decided_at IS NULL)),
    CONSTRAINT news_surface_requests_surface_check CHECK (char_length(surface) BETWEEN 1 AND 40),
    CONSTRAINT news_surface_requests_note_check CHECK (note IS NULL OR char_length(note) <= 2000)
);
COMMENT ON TABLE news_surface_requests IS
    'The other Teams'' sites a News version asks for and their answer (docs/news-workflow.md "Another Team''s site"): waiting, accepted, declined, dropped (not accepted when YK approved) or removed (the site''s Leader took it off before it was published).';
CREATE INDEX IF NOT EXISTS news_surface_requests_news_idx ON news_surface_requests (news_id);
CREATE INDEX IF NOT EXISTS news_surface_requests_surface_idx ON news_surface_requests (surface, asked_at);
