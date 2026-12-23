SET LOCAL lock_timeout = '5s';

-- Refuses while a notice is kept: dropping the tables would lose what the
-- Leaders wrote. The release before neither reads nor writes them, so a code
-- rollback needs no down; run this only to remove an unused feature.
LOCK TABLE team_notices IN ACCESS EXCLUSIVE MODE;

DO $$
BEGIN
    IF EXISTS (SELECT 1 FROM team_notices) THEN
        RAISE EXCEPTION 'refusing to drop the Teams'' notices while they hold rows';
    END IF;
END
$$;

DROP TABLE IF EXISTS team_notice_scope;
DROP TABLE IF EXISTS team_notices;
