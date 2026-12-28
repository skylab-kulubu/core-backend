SET LOCAL lock_timeout = '5s';

-- 20261224100000 added these NOT VALID. Validating them here, after it has
-- committed, scans the three tables while they are still read and written
-- (SHARE UPDATE EXCLUSIVE).
ALTER TABLE competitions VALIDATE CONSTRAINT competitions_team_size_check;
ALTER TABLE competition_entrants VALIDATE CONSTRAINT competition_entrants_team_name_check;
ALTER TABLE competition_audit_events VALIDATE CONSTRAINT competition_audit_events_kind_check;
