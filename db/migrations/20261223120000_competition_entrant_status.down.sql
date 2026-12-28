-- Rolling back drops the columns. It refuses while one of them holds
-- something: nothing else says who changed an Entrant's status, or why a
-- score came back.
SET LOCAL lock_timeout = '5s';

DO $$
BEGIN
    IF to_regclass('public.competition_entrants') IS NULL OR to_regclass('public.competition_submissions') IS NULL THEN
        RETURN;
    END IF;
    LOCK TABLE competition_entrants, competition_submissions IN ACCESS EXCLUSIVE MODE;
    IF EXISTS (SELECT 1 FROM competition_entrants WHERE status_changed_at IS NOT NULL)
        OR EXISTS (SELECT 1 FROM competition_submissions WHERE restores_id IS NOT NULL)
    THEN
        RAISE EXCEPTION 'entrant status changes or restored scores exist; rolling back 20261223120000 would drop who made them and why';
    END IF;
    DROP TRIGGER IF EXISTS competition_entrants_require_active_status_changer ON competition_entrants;
    ALTER TABLE competition_entrants
        DROP COLUMN IF EXISTS status_basis,
        DROP COLUMN IF EXISTS status_changed_at,
        DROP COLUMN IF EXISTS status_changed_by;
    ALTER TABLE competition_submissions
        DROP CONSTRAINT IF EXISTS competition_submissions_restore_has_reason,
        DROP COLUMN IF EXISTS restore_reason,
        DROP COLUMN IF EXISTS restores_id;
END
$$;
