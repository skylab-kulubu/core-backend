SET LOCAL lock_timeout = '5s';

-- The preceding release runs on the wider checks, and narrower ones would
-- refuse the club_membership.year rows already written: they stay.
SELECT 1;
