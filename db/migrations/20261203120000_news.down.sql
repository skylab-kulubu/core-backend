SET LOCAL lock_timeout = '5s';

-- Refuses while a News is kept: dropping the tables would lose the
-- drafts, versions and audit record of the club's and the Teams' News.
-- The release before neither reads nor writes them, so a code rollback
-- needs no down; run this only to remove an unused feature (NEWS_WORKFLOW
-- off and no News ever written).
LOCK TABLE news, news_versions, news_version_media, news_events IN ACCESS EXCLUSIVE MODE;

DO $$
BEGIN
    IF EXISTS (SELECT 1 FROM news) OR EXISTS (SELECT 1 FROM news_events) THEN
        RAISE EXCEPTION 'refusing to drop the News tables while they hold rows';
    END IF;
END
$$;

DROP TRIGGER IF EXISTS news_events_append_only ON news_events;
DROP FUNCTION IF EXISTS news_events_append_only();
DROP TABLE IF EXISTS news_events;
DROP TABLE IF EXISTS news_version_media;
ALTER TABLE IF EXISTS news DROP CONSTRAINT IF EXISTS news_draft_version_fk;
ALTER TABLE IF EXISTS news DROP CONSTRAINT IF EXISTS news_pending_version_fk;
ALTER TABLE IF EXISTS news DROP CONSTRAINT IF EXISTS news_live_version_fk;
DROP TABLE IF EXISTS news_versions;
DROP TABLE IF EXISTS news;
