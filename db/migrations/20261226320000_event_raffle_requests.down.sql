-- Rolling back drops the column and its index. It refuses while a raffle was
-- drawn with a key: a request repeated after the rollback would draw a second
-- time. The release before runs on the schema as it is, so rolling the image
-- back does not need this.
SET LOCAL lock_timeout = '5s';

DO $$
BEGIN
    IF to_regclass('public.event_raffles') IS NOT NULL
        AND EXISTS (SELECT 1 FROM information_schema.columns
            WHERE table_schema = 'public' AND table_name = 'event_raffles' AND column_name = 'request_hash')
    THEN
        LOCK TABLE event_raffles IN ACCESS EXCLUSIVE MODE;
        IF EXISTS (SELECT 1 FROM event_raffles WHERE request_hash IS NOT NULL) THEN
            RAISE EXCEPTION 'raffles with a request key exist; rolling back 20261226320000 would drop the keys';
        END IF;
        DROP INDEX IF EXISTS event_raffles_request_key;
        ALTER TABLE event_raffles DROP COLUMN IF EXISTS request_hash;
    END IF;
END
$$;
