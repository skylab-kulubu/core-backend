-- Rolling back drops the imports. It refuses while one exists: its ledger rows
-- are never deleted, and the release before reads no score of theirs.
SET LOCAL lock_timeout = '5s';

DO $$
BEGIN
    IF to_regclass('public.competition_imports') IS NULL THEN
        RETURN;
    END IF;
    LOCK TABLE competition_imports, competition_submissions IN ACCESS EXCLUSIVE MODE;
    IF EXISTS (SELECT 1 FROM competition_imports)
        OR EXISTS (SELECT 1 FROM competition_submissions WHERE external_rank IS NOT NULL)
    THEN
        RAISE EXCEPTION 'imported competition results exist; rolling back 20261224770000 would lose them';
    END IF;
    -- The constraints and the import's index go with the columns.
    ALTER TABLE competition_submissions
        DROP CONSTRAINT IF EXISTS competition_submissions_import_check,
        DROP COLUMN IF EXISTS import_id, DROP COLUMN IF EXISTS external_rank;
    DROP INDEX IF EXISTS competition_submissions_live_manual_idx;
    CREATE UNIQUE INDEX competition_submissions_live_manual_idx
        ON competition_submissions (stage_id, entrant_id)
        WHERE source = 'manual' AND item_id IS NULL AND revoked_at IS NULL;
END
$$;

DROP TABLE IF EXISTS competition_imports;
