SET LOCAL lock_timeout = '5s';

-- Refuses while a job waits or stopped: dropping the outbox would lose what
-- inscribed must still get. Done jobs and the consistency reports go with
-- the tables; the publisher's notices are deleted first (the kind leaves
-- the check). The release before neither reads nor writes them, so a code
-- rollback needs no down; run this only to remove an unused publisher.
LOCK TABLE news_publications, news_notices IN ACCESS EXCLUSIVE MODE;

DO $$
BEGIN
    IF EXISTS (SELECT 1 FROM news_publications WHERE state IN ('pending', 'stopped')) THEN
        RAISE EXCEPTION 'refusing to drop the News publisher while a job waits or stopped';
    END IF;
END
$$;

DELETE FROM news_notices WHERE kind IN ('sync_failing', 'sync_drift');
ALTER TABLE news_notices DROP CONSTRAINT IF EXISTS news_notices_kind_check;
ALTER TABLE news_notices ADD CONSTRAINT news_notices_kind_check CHECK (kind IN (
    'review_requested', 'approval_requested', 'reminder', 'decided', 'dropped', 'published', 'restricted'));

DROP TABLE IF EXISTS news_consistency_checks;
DROP TABLE IF EXISTS news_publications;
DROP FUNCTION IF EXISTS news_publications_guard();
ALTER TABLE news DROP CONSTRAINT IF EXISTS news_inscribed_digest_check;
ALTER TABLE news DROP COLUMN IF EXISTS sync_failing_since;
ALTER TABLE news DROP COLUMN IF EXISTS inscribed_digest;
