SET LOCAL lock_timeout = '5s';

-- Mails not sent yet are dropped with their table; the reviews stay.
DROP TABLE IF EXISTS access_review_mails;
ALTER TABLE IF EXISTS access_reviews DROP COLUMN IF EXISTS last_notice;
