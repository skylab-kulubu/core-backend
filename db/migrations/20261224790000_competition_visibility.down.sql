-- Rolling back drops who sees the tables and what the earlier ones are
-- computed from: the release before reads neither, and shows no table. It
-- refuses while one is not hidden: what the organizers set, a freeze included,
-- would be lost.
SET LOCAL lock_timeout = '5s';

DO $$
BEGIN
    IF NOT EXISTS (
        SELECT 1 FROM information_schema.columns
        WHERE table_schema = 'public' AND table_name = 'competition_stages' AND column_name = 'visibility'
    ) THEN
        RETURN;
    END IF;
    LOCK TABLE competitions, competition_stages IN ACCESS EXCLUSIVE MODE;
    IF EXISTS (SELECT 1 FROM competition_stages WHERE visibility <> 'hidden') THEN
        RAISE EXCEPTION 'competition tables are open; rolling back 20261224790000 would lose who sees them';
    END IF;
    ALTER TABLE competition_stages DROP COLUMN IF EXISTS freeze_at, DROP COLUMN visibility;
    ALTER TABLE competitions DROP COLUMN IF EXISTS closed_at;
END
$$;

DROP TABLE IF EXISTS competition_stage_past_settings;
