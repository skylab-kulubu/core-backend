SET LOCAL lock_timeout = '5s';

-- Refuses while an update is kept: dropping the table would lose what the
-- Leaders wrote. The release before neither reads nor writes it, so a code
-- rollback needs no down; run this only to remove an unused feature.
LOCK TABLE team_status_updates IN ACCESS EXCLUSIVE MODE;

DO $$
BEGIN
    IF EXISTS (SELECT 1 FROM team_status_updates) THEN
        RAISE EXCEPTION 'refusing to drop the Teams'' status updates while they hold rows';
    END IF;
END
$$;

DROP TABLE IF EXISTS team_status_updates;
