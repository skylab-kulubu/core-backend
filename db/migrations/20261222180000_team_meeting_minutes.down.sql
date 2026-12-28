SET LOCAL lock_timeout = '5s';

-- Refuses while minutes are kept: dropping the table would lose what the
-- Teams wrote. The release before neither reads nor writes it, so a code
-- rollback needs no down; run this only to remove an unused feature.
LOCK TABLE team_meeting_minutes IN ACCESS EXCLUSIVE MODE;

DO $$
BEGIN
    IF EXISTS (SELECT 1 FROM team_meeting_minutes) THEN
        RAISE EXCEPTION 'refusing to drop the team meetings'' minutes while they hold rows';
    END IF;
END
$$;

DROP TABLE IF EXISTS team_action_item_requests;
DROP TABLE IF EXISTS team_meeting_minutes;
