SET LOCAL lock_timeout = '5s';

-- Roll back only while no request waits. Finished rows are a person's own
-- recent list and the pause after a denial.
DO $$
BEGIN
    IF to_regclass('public.access_requests') IS NOT NULL THEN
        LOCK TABLE access_requests IN ACCESS EXCLUSIVE MODE;
        IF EXISTS (SELECT 1 FROM access_requests WHERE status = 'pending') THEN
            RAISE EXCEPTION 'refusing to drop access_requests while a request waits';
        END IF;
    END IF;
END
$$;

DROP TABLE IF EXISTS access_requests;
