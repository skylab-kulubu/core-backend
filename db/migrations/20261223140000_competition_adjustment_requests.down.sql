-- Rolling back drops the column and its index. It refuses while an adjustment
-- was written with a key: a request repeated after the rollback would write
-- its penalty a second time.
SET LOCAL lock_timeout = '5s';

DO $$
BEGIN
    IF to_regclass('public.competition_adjustments') IS NOT NULL
        AND EXISTS (SELECT 1 FROM information_schema.columns
            WHERE table_schema = 'public' AND table_name = 'competition_adjustments' AND column_name = 'request_hash')
    THEN
        LOCK TABLE competition_adjustments IN ACCESS EXCLUSIVE MODE;
        IF EXISTS (SELECT 1 FROM competition_adjustments WHERE request_hash IS NOT NULL) THEN
            RAISE EXCEPTION 'competition adjustments with a request key exist; rolling back 20261223140000 would drop the keys';
        END IF;
        DROP INDEX IF EXISTS competition_adjustments_request_key;
        ALTER TABLE competition_adjustments DROP COLUMN IF EXISTS request_hash;
    END IF;
END
$$;
