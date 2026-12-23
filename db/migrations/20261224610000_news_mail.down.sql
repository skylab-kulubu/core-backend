-- Rolling back forgets the sends and what they answered: a mail still waiting
-- does not go. The release before cannot tell of one that failed, so those
-- notices go before the check is restored.
SET LOCAL lock_timeout = '5s';

DELETE FROM news_notices WHERE kind = 'mail_failed';
ALTER TABLE news_notices DROP CONSTRAINT IF EXISTS news_notices_kind_check;
ALTER TABLE news_notices ADD CONSTRAINT news_notices_kind_check CHECK (kind IN (
    'review_requested', 'approval_requested', 'reminder', 'decided', 'dropped', 'published', 'restricted', 'sync_failing',
    'sync_drift'));
DROP TABLE IF EXISTS news_mail_outbox;
ALTER TABLE news_versions DROP COLUMN IF EXISTS email_due;
ALTER TABLE news_versions DROP COLUMN IF EXISTS leader_email;
