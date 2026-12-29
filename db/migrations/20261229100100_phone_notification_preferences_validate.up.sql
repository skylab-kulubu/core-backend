SET LOCAL lock_timeout = '5s';

-- 20261229100000 widened this check NOT VALID. Validating it here, after it
-- has committed, scans the table while it is still read and written
-- (SHARE UPDATE EXCLUSIVE).
ALTER TABLE communication_preferences VALIDATE CONSTRAINT communication_preferences_category_check;
