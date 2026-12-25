SET LOCAL lock_timeout = '5s';

-- Loses the counts of the clicks whose rows are deleted, which the up cannot
-- count again, and which links are the News's shared ones: they become their
-- creators'. The release before neither reads nor writes any of it, so a code
-- rollback needs no down.
DROP TABLE IF EXISTS news_click_days;
ALTER TABLE urls DROP COLUMN IF EXISTS page_news_id, DROP COLUMN IF EXISTS news_id;
