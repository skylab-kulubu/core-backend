-- Rolling back drops the column and its index. It refuses while a score was
-- written with a key: the ledger would lose which request wrote it, and a
-- request repeated after the rollback would be refused instead of answered.
SET LOCAL lock_timeout = '5s';

DO $$
BEGIN
    IF to_regclass('public.competition_submissions') IS NOT NULL
        AND EXISTS (SELECT 1 FROM information_schema.columns
            WHERE table_schema = 'public' AND table_name = 'competition_submissions' AND column_name = 'request_hash')
    THEN
        LOCK TABLE competition_submissions IN ACCESS EXCLUSIVE MODE;
        IF EXISTS (SELECT 1 FROM competition_submissions WHERE request_hash IS NOT NULL) THEN
            RAISE EXCEPTION 'competition scores with a request key exist; rolling back 20261223190000 would drop the keys';
        END IF;
        DROP INDEX IF EXISTS competition_submissions_request_key;
        ALTER TABLE competition_submissions DROP COLUMN IF EXISTS request_hash;
    END IF;
END
$$;
