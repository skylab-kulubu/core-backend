SET LOCAL lock_timeout = '5s';

-- Refuses while a series or a meeting is kept: dropping the tables would
-- lose the Teams' meetings. The release before neither reads nor writes
-- them, so a code rollback needs no down; run this only to remove an
-- unused feature.
LOCK TABLE team_meeting_series, team_meetings IN ACCESS EXCLUSIVE MODE;

DO $$
BEGIN
    IF EXISTS (SELECT 1 FROM team_meeting_series) OR EXISTS (SELECT 1 FROM team_meetings) THEN
        RAISE EXCEPTION 'refusing to drop the team workspace''s meetings while they hold rows';
    END IF;
END
$$;

DROP TABLE IF EXISTS team_meeting_scope;
DROP TABLE IF EXISTS team_meetings;
DROP TABLE IF EXISTS team_meeting_series_scope;
DROP TABLE IF EXISTS team_meeting_series;
