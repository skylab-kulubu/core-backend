SET LOCAL lock_timeout = '5s';

ALTER TABLE certificate_mails DROP COLUMN IF EXISTS via_notification;
