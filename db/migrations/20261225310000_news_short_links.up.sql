SET LOCAL lock_timeout = '5s';

-- The short links of a News and the clicks on them, by day
-- (docs/news-workflow.md "Short link", "Measures").
--
-- urls.news_id is the News whose page a link opens, whoever made it. The
-- clicks on such a link are counted in news_click_days with the click row
-- itself; the counts stay when the click rows are deleted. No person,
-- address or browser in them.
--
-- The release before neither reads nor writes either: a click it takes while
-- this one starts is in url_hits alone.
--
-- The next migration binds the links made before and counts their clicks: a
-- hop waits for this one's lock on urls, which is short.
ALTER TABLE urls ADD COLUMN IF NOT EXISTS news_id UUID;
DO $$
BEGIN
    IF NOT EXISTS (
        SELECT 1 FROM pg_constraint
        WHERE conrelid = 'public.urls'::regclass AND conname = 'urls_news_id_fkey'
    ) THEN
        ALTER TABLE urls ADD CONSTRAINT urls_news_id_fkey FOREIGN KEY (news_id) REFERENCES news (id) ON DELETE SET NULL NOT VALID;
    END IF;
END
$$;
-- squawk-ignore require-concurrent-index-creation -- no link has a News yet, so the index is empty, and the ALTER above already locks the table in this transaction
CREATE INDEX IF NOT EXISTS urls_news_idx ON urls (news_id) WHERE news_id IS NOT NULL;
COMMENT ON COLUMN urls.news_id IS
    'The News whose page the link opens; its clicks are counted for the News (news_click_days).';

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
