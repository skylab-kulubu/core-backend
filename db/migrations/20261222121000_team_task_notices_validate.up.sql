SET LOCAL lock_timeout = '5s';

-- 20261222120000 widened these checks NOT VALID. Validating them here, after
-- it has committed, scans the tables while they are still read and written
-- (SHARE UPDATE EXCLUSIVE).
ALTER TABLE mail_outbox VALIDATE CONSTRAINT mail_outbox_kind_check;
ALTER TABLE communication_preferences VALIDATE CONSTRAINT communication_preferences_category_check;
