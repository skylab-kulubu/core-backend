SET LOCAL lock_timeout = '5s';

-- The release before neither writes nor reads the table. A mail still
-- waiting in it is not sent by that release.
DROP TABLE IF EXISTS mail_outbox;
