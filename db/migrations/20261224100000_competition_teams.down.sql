-- Rolling back drops the teams' settings. It refuses while a team, a hidden
-- member's name or a team's change in the lifecycle record exists: nothing
-- else keeps them.
SET LOCAL lock_timeout = '5s';

DO $$
BEGIN
    IF to_regclass('public.competition_hidden_members') IS NULL THEN
        RETURN;
    END IF;
    LOCK TABLE competition_entrants, competition_hidden_members, competition_audit_events IN ACCESS EXCLUSIVE MODE;
    IF EXISTS (SELECT 1 FROM competition_entrants WHERE kind = 'team')
        OR EXISTS (SELECT 1 FROM competition_hidden_members)
        OR EXISTS (SELECT 1 FROM competition_audit_events WHERE kind IN ('member_joined', 'member_left', 'entrant_renamed'))
    THEN
        RAISE EXCEPTION 'competition teams exist; rolling back 20261224100000 would lose their members'' names and changes';
    END IF;
    ALTER TABLE competition_audit_events DROP CONSTRAINT IF EXISTS competition_audit_events_kind_check;
    ALTER TABLE competition_audit_events
        ADD CONSTRAINT competition_audit_events_kind_check CHECK (kind IN (
            'created', 'updated', 'status', 'archived', 'restored', 'entrant_status',
            'published', 'staff_granted', 'staff_revoked', 'series_attached', 'series_detached',
            'name_hidden', 'copied_from'));
    ALTER TABLE competition_entrants DROP CONSTRAINT IF EXISTS competition_entrants_team_name_check;
    ALTER TABLE competitions
        DROP CONSTRAINT IF EXISTS competitions_team_size_check,
        DROP COLUMN IF EXISTS team_max,
        DROP COLUMN IF EXISTS team_min;
END
$$;

DROP INDEX IF EXISTS competition_entrants_team_name_key;
DROP TABLE IF EXISTS competition_hidden_members;
DROP TABLE IF EXISTS competition_result_members;
DROP FUNCTION IF EXISTS public.competition_result_members_append_only();
