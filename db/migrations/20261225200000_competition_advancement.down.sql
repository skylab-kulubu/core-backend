-- Rolling back refuses while a Competition has a second Stage, a result was
-- made of several, somebody advanced, or the lifecycle record says so: the
-- release before reads the first Stage alone and would show its ranking as the
-- result, and rows of the two ledgers are never deleted.
SET LOCAL lock_timeout = '5s';

DO $$
BEGIN
    IF to_regclass('public.competition_advancements') IS NULL THEN
        RETURN;
    END IF;
    LOCK TABLE competitions, competition_stages, competition_results, competition_advancements,
        competition_advancement_entrants, competition_audit_events IN ACCESS EXCLUSIVE MODE;
    IF EXISTS (SELECT 1 FROM competition_advancements)
        OR EXISTS (SELECT 1 FROM competition_stages WHERE position > 1)
        OR EXISTS (SELECT 1 FROM competition_results WHERE composite IS NOT NULL)
        OR EXISTS (SELECT 1 FROM competition_audit_events
            WHERE kind IN ('stage_added', 'stage_archived', 'stage_advanced', 'advancement_revoked'))
    THEN
        RAISE EXCEPTION 'competitions with several stages exist; rolling back 20261225200000 would lose them';
    END IF;
    ALTER TABLE competitions DROP COLUMN IF EXISTS composite;
    ALTER TABLE competition_results DROP COLUMN IF EXISTS composite;
    ALTER TABLE competition_stages DROP COLUMN IF EXISTS weight, DROP COLUMN IF EXISTS archived_at;
    ALTER TABLE competition_audit_events DROP CONSTRAINT IF EXISTS competition_audit_events_kind_check;
    ALTER TABLE competition_audit_events
        ADD CONSTRAINT competition_audit_events_kind_check CHECK (kind IN (
            'created', 'updated', 'status', 'archived', 'restored', 'entrant_status',
            'published', 'staff_granted', 'staff_revoked', 'series_attached', 'series_detached',
            'name_hidden', 'name_shown', 'copied_from', 'member_joined', 'member_left', 'entrant_renamed',
            'award_created', 'award_updated', 'award_deleted', 'award_archived', 'award_restored',
            'award_given', 'award_taken', 'results_imported', 'import_reverted', 'emails_exported'));
END
$$;

DROP TABLE IF EXISTS competition_advancement_entrants;
DROP TABLE IF EXISTS competition_advancements;
DROP FUNCTION IF EXISTS public.competition_advancement_entrants_fixed();
