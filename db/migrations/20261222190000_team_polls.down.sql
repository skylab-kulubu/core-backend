SET LOCAL lock_timeout = '5s';

-- Refuses while a poll is kept: dropping the tables would lose the Teams'
-- polls and their results. The release before neither reads nor writes
-- them, so a code rollback needs no down; run this only to remove an unused
-- feature.
LOCK TABLE team_polls, team_poll_options, team_poll_votes IN ACCESS EXCLUSIVE MODE;

DO $$
BEGIN
    IF EXISTS (SELECT 1 FROM team_polls) THEN
        RAISE EXCEPTION 'refusing to drop the team workspace''s polls while they hold rows';
    END IF;
END
$$;

DROP TABLE IF EXISTS team_poll_option_totals;
DROP TABLE IF EXISTS team_poll_votes;
DROP TABLE IF EXISTS team_poll_options;
DROP TABLE IF EXISTS team_poll_scope;
DROP TABLE IF EXISTS team_polls;
