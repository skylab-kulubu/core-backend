SET LOCAL lock_timeout = '5s';

-- As 20261228200000 left it: the same check, NOT VALID.
ALTER TABLE competition_audit_events DROP CONSTRAINT IF EXISTS competition_audit_events_actor_basis_check;
ALTER TABLE competition_audit_events
    ADD CONSTRAINT competition_audit_events_actor_basis_check
        CHECK (actor_basis IN ('privileged', 'leader', 'member_setting', 'staff', 'judge', 'entrant')) NOT VALID;
