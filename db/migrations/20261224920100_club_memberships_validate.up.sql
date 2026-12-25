SET LOCAL lock_timeout = '5s';

-- 20261224920000 added these NOT VALID. Validating them here, after it has
-- committed, scans the Seasons while they are still read and written (SHARE
-- UPDATE EXCLUSIVE).
ALTER TABLE seasons VALIDATE CONSTRAINT seasons_membership_check;
ALTER TABLE seasons VALIDATE CONSTRAINT seasons_membership_updated_by_fkey;
