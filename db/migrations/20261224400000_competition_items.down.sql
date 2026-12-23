-- Rolling back drops the questions and the verdicts on them. It refuses
-- while a question exists: nothing else keeps it, and a verdict cannot be
-- without one.
SET LOCAL lock_timeout = '5s';

DO $$
BEGIN
    IF to_regclass('public.competition_items') IS NULL THEN
        RETURN;
    END IF;
    LOCK TABLE competition_items, competition_submissions IN ACCESS EXCLUSIVE MODE;
    IF EXISTS (SELECT 1 FROM competition_items) THEN
        RAISE EXCEPTION 'competition questions exist; rolling back 20261224400000 would lose them and their verdicts';
    END IF;
    ALTER TABLE competition_submissions DROP CONSTRAINT IF EXISTS competition_submissions_manual_says;
    -- The live score index and the constraints on them go with the columns.
    ALTER TABLE competition_submissions DROP COLUMN IF EXISTS verdict, DROP COLUMN IF EXISTS item_id;
    IF NOT EXISTS (
        SELECT 1 FROM pg_constraint
        WHERE conrelid = 'public.competition_submissions'::regclass
          AND conname = 'competition_submissions_check'
    ) THEN
        ALTER TABLE competition_submissions
            ADD CONSTRAINT competition_submissions_check CHECK (source <> 'manual' OR value IS NOT NULL);
    END IF;
    CREATE UNIQUE INDEX IF NOT EXISTS competition_submissions_live_manual_idx
        ON competition_submissions (stage_id, entrant_id)
        WHERE source = 'manual' AND revoked_at IS NULL;
END
$$;

DROP TABLE IF EXISTS competition_items;
