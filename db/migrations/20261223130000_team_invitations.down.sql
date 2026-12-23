SET LOCAL lock_timeout = '5s';

-- Roll back only while no invitation waits: a waiting one is a promise
-- mailed to a person. Finished rows are only the panel's recent list.
DO $$
BEGIN
    IF to_regclass('public.team_invitations') IS NOT NULL THEN
        LOCK TABLE team_invitations IN ACCESS EXCLUSIVE MODE;
        IF EXISTS (SELECT 1 FROM team_invitations WHERE status = 'pending') THEN
            RAISE EXCEPTION 'refusing to drop team_invitations while an invitation waits';
        END IF;
    END IF;
END
$$;

DROP TABLE IF EXISTS team_invitation_address_counts;
DROP TABLE IF EXISTS team_invitations;
