-- Rolling back drops the published results. It refuses while one exists: the
-- snapshot is the only record of what was published, and so it does while a
-- name is hidden: nothing else keeps the objection. Without either,
-- public_results decides nothing yet, so its value may go.
SET LOCAL lock_timeout = '5s';

DO $$
BEGIN
    IF to_regclass('public.competition_results') IS NOT NULL THEN
        LOCK TABLE competition_results IN ACCESS EXCLUSIVE MODE;
        IF EXISTS (SELECT 1 FROM competition_results) THEN
            RAISE EXCEPTION 'published competition results exist; export them before rolling back 20261223210000';
        END IF;
    END IF;
    IF EXISTS (SELECT 1 FROM information_schema.columns
        WHERE table_schema = 'public' AND table_name = 'competition_entrants' AND column_name = 'name_hidden')
    THEN
        LOCK TABLE competition_entrants IN ACCESS EXCLUSIVE MODE;
        IF EXISTS (SELECT 1 FROM competition_entrants WHERE name_hidden) THEN
            RAISE EXCEPTION 'hidden entrant names exist; rolling back 20261223210000 would show them again';
        END IF;
    END IF;
END
$$;

DROP TABLE IF EXISTS competition_result_rows;
DROP TABLE IF EXISTS competition_results;
DROP FUNCTION IF EXISTS public.competition_result_rows_append_only();
DROP FUNCTION IF EXISTS public.competition_results_append_only();
ALTER TABLE IF EXISTS competition_entrants DROP COLUMN IF EXISTS name_hidden;
ALTER TABLE IF EXISTS competitions DROP COLUMN IF EXISTS public_results;
