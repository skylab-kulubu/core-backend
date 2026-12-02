SET LOCAL lock_timeout = '5s';

-- Refuses while a version has left the draft or a notice waits: dropping
-- the columns would lose YK's terms and how a version went out. The release
-- before neither reads nor writes them, so a code rollback needs no down;
-- run this only to remove an unused workflow.
LOCK TABLE news, news_versions IN ACCESS EXCLUSIVE MODE;

DO $$
BEGIN
    IF EXISTS (SELECT 1 FROM news_versions WHERE state <> 'draft')
        OR to_regclass('public.news_notices') IS NOT NULL AND EXISTS (SELECT 1 FROM news_notices) THEN
        RAISE EXCEPTION 'refusing to drop the News workflow while a version left its draft or a notice is kept';
    END IF;
END
$$;

DROP TABLE IF EXISTS news_notices;
DROP FUNCTION IF EXISTS news_version_publishable(UUID);
DROP TRIGGER IF EXISTS news_versions_pointers_check ON news_versions;
DROP TRIGGER IF EXISTS news_pointers_check ON news;
DROP FUNCTION IF EXISTS news_pointers_check();
DROP TRIGGER IF EXISTS news_versions_guard ON news_versions;
DROP FUNCTION IF EXISTS news_versions_guard();
DROP FUNCTION IF EXISTS news_version_narrows(news_versions);
DROP TRIGGER IF EXISTS news_versions_frozen ON news_versions;
DROP FUNCTION IF EXISTS news_versions_frozen();
DROP INDEX IF EXISTS news_versions_waiting_idx;
DROP INDEX IF EXISTS news_versions_due_idx;
DROP INDEX IF EXISTS news_versions_one_live_idx;
ALTER TABLE news_versions DROP CONSTRAINT IF EXISTS news_versions_restricted_from_fk;
ALTER TABLE news_versions DROP CONSTRAINT IF EXISTS news_versions_approval_check;
ALTER TABLE news_versions DROP COLUMN IF EXISTS featured_ended_at;
ALTER TABLE news_versions DROP COLUMN IF EXISTS reminded_at;
ALTER TABLE news_versions DROP COLUMN IF EXISTS published_at;
ALTER TABLE news_versions DROP COLUMN IF EXISTS approved_featured_until;
ALTER TABLE news_versions DROP COLUMN IF EXISTS approved_publish_at;
ALTER TABLE news_versions DROP COLUMN IF EXISTS restricted_from_version_id;
ALTER TABLE news_versions DROP COLUMN IF EXISTS approval;
ALTER TABLE news DROP COLUMN IF EXISTS expired_at;
