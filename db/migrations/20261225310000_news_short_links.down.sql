SET LOCAL lock_timeout = '5s';

-- Loses the counts of the clicks whose rows are deleted; the rest are counted
-- again by the up. The release before neither reads nor writes either, so a
-- code rollback needs no down.
DROP TABLE IF EXISTS news_click_days;
ALTER TABLE urls DROP COLUMN IF EXISTS news_id;
