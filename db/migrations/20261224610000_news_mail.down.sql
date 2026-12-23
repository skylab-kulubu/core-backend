SET LOCAL lock_timeout = '5s';

-- Refuses while a send is recorded, or an approved e-mail waits for its News
-- to be published: without the rows core forgets that a News already went to
-- an audience and would mail it again, and a waiting one never goes. A version
-- that came back waits for nothing, whatever it still says. The release before
-- neither reads nor writes any of it, so a code rollback needs no down
-- (docs/news-workflow.md "E-mail").
LOCK TABLE news_versions, news_mail_outbox IN ACCESS EXCLUSIVE MODE;

DO $$
BEGIN
    IF EXISTS (SELECT 1 FROM news_mail_outbox)
        OR EXISTS (SELECT 1 FROM news_versions WHERE email_due AND state IN ('approved', 'live', 'superseded')) THEN
        RAISE EXCEPTION 'refusing to drop the News e-mails while there are any';
    END IF;
END
$$;

-- The release before cannot tell of a mail that failed, so those notices go
-- before the check is restored.
DELETE FROM news_notices WHERE kind = 'mail_failed';
ALTER TABLE news_notices DROP CONSTRAINT IF EXISTS news_notices_kind_check;
ALTER TABLE news_notices ADD CONSTRAINT news_notices_kind_check CHECK (kind IN (
    'review_requested', 'approval_requested', 'reminder', 'decided', 'dropped', 'published', 'restricted', 'sync_failing',
    'sync_drift'));
DROP TABLE IF EXISTS news_mail_outbox;
ALTER TABLE news_versions DROP COLUMN IF EXISTS email_due;
ALTER TABLE news_versions DROP COLUMN IF EXISTS leader_email;
