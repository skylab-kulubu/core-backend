-- Rolling back drops the published results. It refuses while one exists: the
-- snapshot is the only record of what was published. Without one,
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
END
$$;

DROP TABLE IF EXISTS competition_result_rows;
DROP TABLE IF EXISTS competition_results;
DROP FUNCTION IF EXISTS public.competition_result_rows_append_only();
DROP FUNCTION IF EXISTS public.competition_results_append_only();
ALTER TABLE IF EXISTS competitions DROP COLUMN IF EXISTS public_results;
