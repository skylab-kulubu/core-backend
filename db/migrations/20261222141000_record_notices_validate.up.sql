SET LOCAL lock_timeout = '5s';

-- 20261222140000 widened this check NOT VALID. Validating it here, after it
-- has committed, scans the queue while it is still read and written (SHARE
-- UPDATE EXCLUSIVE).
ALTER TABLE mail_outbox VALIDATE CONSTRAINT mail_outbox_kind_check;
