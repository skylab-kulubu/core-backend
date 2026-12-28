SET LOCAL lock_timeout = '5s';

-- What core still owes the sites that show a News (docs/news-workflow.md
-- "Site revalidation"): one message per News and surface, written in the
-- transaction that records inscribed's new state, deleted once the site took
-- it or core gave up. A later change replaces the waiting one. No foreign
-- key: a purged News's page must still leave the site's cache.
--
-- A new table: the release before runs on the new schema and never reads it.
CREATE TABLE IF NOT EXISTS news_revalidations (
    id UUID NOT NULL,
    news_id UUID NOT NULL,
    surface TEXT NOT NULL,
    slug TEXT NOT NULL,
    kind TEXT NOT NULL,
    event TEXT NOT NULL,
    created_at TIMESTAMPTZ NOT NULL,
    attempts INT NOT NULL DEFAULT 0,
    next_attempt_at TIMESTAMPTZ NOT NULL,
    claimed_until TIMESTAMPTZ,
    PRIMARY KEY (news_id, surface),
    CONSTRAINT news_revalidations_id_key UNIQUE (id),
    CONSTRAINT news_revalidations_event_check CHECK (event IN ('published', 'removed'))
);

CREATE INDEX IF NOT EXISTS news_revalidations_due_idx ON news_revalidations (next_attempt_at);
