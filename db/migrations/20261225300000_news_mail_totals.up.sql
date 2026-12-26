SET LOCAL lock_timeout = '5s';

-- What came of a News's e-mails, every send of it together
-- (docs/news-workflow.md "Measures"): one row per News, read from SkyNotify
-- and kept once SkyNotify deletes its opens and clicks. No person, address
-- or link in it; a group of fewer than ten is not written down at all
-- (small_group).
--
-- The release before neither reads nor writes the table.
CREATE TABLE IF NOT EXISTS news_mail_totals (
    news_id      UUID        PRIMARY KEY REFERENCES news (id) ON DELETE CASCADE,
    sends        BIGINT,
    recipients   BIGINT,
    sent         BIGINT,
    -- NULL here and below: not known.
    undelivered  BIGINT,
    tracked      BIGINT,
    openers      BIGINT,
    clickers     BIGINT,
    small_group  BOOLEAN     NOT NULL DEFAULT false,
    -- When SkyNotify last answered; NULL: it never has.
    read_at      TIMESTAMPTZ,
    -- When SkyNotify stops counting the opens and clicks; NULL: it counts none.
    tracking_open_until TIMESTAMPTZ,
    next_read_at TIMESTAMPTZ NOT NULL,
    CONSTRAINT news_mail_totals_read_check CHECK (num_nulls(read_at, sends, recipients, sent) IN (0, 4)),
    CONSTRAINT news_mail_totals_small_check CHECK (NOT small_group OR num_nonnulls(tracked, openers, clickers) = 0),
    CONSTRAINT news_mail_totals_count_check CHECK (LEAST(sends, recipients, sent, undelivered, tracked, openers, clickers) >= 0)
);
COMMENT ON TABLE news_mail_totals IS
    'What came of a News''s e-mails, all its sends together, as SkyNotify last answered (docs/news-workflow.md "Measures"). Stays as long as the News.';
COMMENT ON COLUMN news_mail_totals.small_group IS
    'Fewer than ten recipients are tracked: tracked, openers and clickers are not kept.';
