SET LOCAL lock_timeout = '5s';

-- The News a Team keeps at the top of its own site (docs/news-workflow.md
-- "Pinned on a Team's site"): at most three at once, each for at most 30
-- days. The site reads them from core (GET /v1/news/pinned?surface=); nothing
-- of it goes to inscribed.
--
-- The release before neither reads nor writes the table.
CREATE TABLE IF NOT EXISTS news_surface_pins (
    -- The register's key (config/news-surfaces.json).
    surface      TEXT        NOT NULL,
    news_id      UUID        NOT NULL REFERENCES news (id) ON DELETE CASCADE,
    pinned_until TIMESTAMPTZ NOT NULL,
    pinned_by    UUID,
    pinned_at    TIMESTAMPTZ NOT NULL,
    PRIMARY KEY (surface, news_id),
    CONSTRAINT news_surface_pins_surface_check CHECK (char_length(surface) BETWEEN 1 AND 40),
    CONSTRAINT news_surface_pins_until_check CHECK (pinned_until > pinned_at AND pinned_until <= pinned_at + interval '720 hours')
);
COMMENT ON TABLE news_surface_pins IS
    'The News a Team pinned on its own site and until when (docs/news-workflow.md "Pinned on a Team''s site"). A row counts while the News is live on the site.';
CREATE INDEX IF NOT EXISTS news_surface_pins_news_idx ON news_surface_pins (news_id);
