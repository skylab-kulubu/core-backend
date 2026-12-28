SET LOCAL lock_timeout = '5s';

-- 20261223170000 added this key and widened this check NOT VALID. Validating
-- them here, after it has committed, scans the queue while it is still read
-- and written (SHARE UPDATE EXCLUSIVE).
ALTER TABLE attendance_mails VALIDATE CONSTRAINT attendance_mails_event_day_fkey;
ALTER TABLE attendance_mails VALIDATE CONSTRAINT attendance_mails_kind_check;
