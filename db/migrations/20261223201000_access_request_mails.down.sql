SET LOCAL lock_timeout = '5s';

-- The mails still waiting (at most 72 hours old) are not sent.
DROP TABLE IF EXISTS access_request_mails;
DROP TABLE IF EXISTS access_request_approvers;
ALTER TABLE IF EXISTS access_requests DROP COLUMN IF EXISTS reminded_at;
