SET LOCAL lock_timeout = '5s';

-- Loses the numbers. SkyNotify gives them again for a News published in the
-- last 90 days; an older one's opens and clicks are gone. The release before
-- neither reads nor writes the table, so a code rollback needs no down.
DROP TABLE IF EXISTS news_mail_totals;
