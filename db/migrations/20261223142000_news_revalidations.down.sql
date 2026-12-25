-- Rolling back drops the outbox. It refuses while a message waits: a site
-- would keep a page core took off. Core sends or gives up on each within
-- minutes; after a code rollback, delete the rows first.
SET LOCAL lock_timeout = '5s';

DO $$
BEGIN
    IF to_regclass('public.news_revalidations') IS NOT NULL THEN
        LOCK TABLE news_revalidations IN ACCESS EXCLUSIVE MODE;
        IF EXISTS (SELECT 1 FROM news_revalidations) THEN
            RAISE EXCEPTION 'messages to the sites wait; rolling back 20261223142000 would drop them';
        END IF;
        DROP TABLE news_revalidations;
    END IF;
END
$$;
