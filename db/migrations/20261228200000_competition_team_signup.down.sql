-- Rolling back refuses while a competitor opened a team or changed one: which
-- teams are theirs would be lost, and a row of the lifecycle record is never
-- deleted. The codes go; the captains ask for new ones.
SET LOCAL lock_timeout = '5s';

DO $$
BEGIN
    LOCK TABLE competition_entrants, competition_audit_events IN ACCESS EXCLUSIVE MODE;
    IF EXISTS (SELECT 1 FROM information_schema.columns
        WHERE table_schema = 'public' AND table_name = 'competition_entrants' AND column_name = 'opened_by_member') THEN
        IF EXISTS (SELECT 1 FROM competition_entrants WHERE opened_by_member) THEN
            RAISE EXCEPTION 'competitors opened teams; rolling back 20261228200000 would forget which';
        END IF;
    END IF;
    IF EXISTS (SELECT 1 FROM competition_audit_events WHERE actor_basis = 'entrant') THEN
        RAISE EXCEPTION 'the lifecycle record has what a competitor did; rolling back 20261228200000 would refuse its rows';
    END IF;
    ALTER TABLE competition_audit_events DROP CONSTRAINT IF EXISTS competition_audit_events_actor_basis_check;
    ALTER TABLE competition_audit_events
        ADD CONSTRAINT competition_audit_events_actor_basis_check
            CHECK (actor_basis IN ('privileged', 'leader', 'member_setting', 'staff', 'judge'));
END
$$;

DROP TABLE IF EXISTS competition_team_invites;
ALTER TABLE competition_entrants DROP COLUMN IF EXISTS opened_by_member;
