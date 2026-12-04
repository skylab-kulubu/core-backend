SET LOCAL lock_timeout = '5s';

ALTER TABLE member_states DROP COLUMN IF EXISTS disabled;
