SET LOCAL lock_timeout = '5s';

-- The short links of a News and the clicks on them, by day
-- (docs/news-workflow.md "Short link", "Measures").
--
-- urls.news_id marks the link everyone shares a News by, which the News
-- manages, as form_id does a form's. urls.page_news_id is the News whose page
-- a link opens, whoever made it. The clicks on such a link are counted in
-- news_click_days with the click row itself; the counts stay when the click
-- rows are deleted. No person, address or browser in them.
--
-- The release before neither reads nor writes any of them: a click it takes
-- while this one starts is in url_hits alone. It opened no shared link, so
-- no link there is becomes one.
--
-- The next migration binds the links made before and counts their clicks.
--
-- Every hop of skyl.app reads urls. news comes first, with the lock the
-- foreign keys below take on it: nobody waits for urls while this one waits
-- for news.
LOCK TABLE news IN SHARE ROW EXCLUSIVE MODE;

CREATE TABLE IF NOT EXISTS news_click_days (
    news_id   UUID   NOT NULL REFERENCES news (id) ON DELETE CASCADE,
    -- In Europe/Istanbul.
    day       DATE   NOT NULL,
    -- A channel the statistics know, 'other', or '' for an untagged click.
    source    TEXT   NOT NULL,
    clicks    BIGINT NOT NULL DEFAULT 0,
    -- Those of clicks from a QR code.
    scans     BIGINT NOT NULL DEFAULT 0,
    -- Link previews and crawlers, not in clicks.
    automated BIGINT NOT NULL DEFAULT 0,
    PRIMARY KEY (news_id, day, source),
    CONSTRAINT news_click_days_count_check CHECK (LEAST(scans, automated) >= 0 AND clicks >= scans)
);
COMMENT ON TABLE news_click_days IS
    'The clicks on a News''s short links by day and channel (docs/news-workflow.md "Measures"). Counted with the click row, kept as long as the News.';

-- The hops wait behind this one's wait for urls: a second at most. Past it
-- nothing is applied, and the release is run again.
SET LOCAL lock_timeout = '1s';
ALTER TABLE urls ADD COLUMN IF NOT EXISTS news_id UUID, ADD COLUMN IF NOT EXISTS page_news_id UUID;
DO $$
BEGIN
    IF NOT EXISTS (
        SELECT 1 FROM pg_constraint
        WHERE conrelid = 'public.urls'::regclass AND conname = 'urls_page_news_id_fkey'
    ) THEN
        ALTER TABLE urls ADD CONSTRAINT urls_page_news_id_fkey FOREIGN KEY (page_news_id) REFERENCES news (id) ON DELETE SET NULL NOT VALID;
    END IF;
END
$$;
-- squawk-ignore require-concurrent-index-creation -- no link has a News yet, so the index is empty, and the ALTER above already locks the table in this transaction
CREATE INDEX IF NOT EXISTS urls_page_news_idx ON urls (page_news_id) WHERE page_news_id IS NOT NULL;
-- squawk-ignore require-concurrent-index-creation -- as above: no link is a News's yet
CREATE UNIQUE INDEX IF NOT EXISTS urls_current_news_idx ON urls (news_id) WHERE news_id IS NOT NULL AND disabled_at IS NULL;
COMMENT ON COLUMN urls.news_id IS
    'The News whose shared short link this is, which manages it (docs/news-workflow.md "Short link"). Like form_id it is no foreign key: the link stays managed when its News is gone.';
COMMENT ON COLUMN urls.page_news_id IS
    'The News whose page the link opens, whoever made it; its clicks are counted for the News (news_click_days).';
