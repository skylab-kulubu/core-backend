-- Rolling back drops the Competitions' lifecycle record. It refuses while a
-- row exists: nothing else keeps it.
SET LOCAL lock_timeout = '5s';

DO $$
BEGIN
    IF to_regclass('public.competition_audit_events') IS NOT NULL THEN
        LOCK TABLE competition_audit_events IN ACCESS EXCLUSIVE MODE;
        IF EXISTS (SELECT 1 FROM competition_audit_events) THEN
            RAISE EXCEPTION 'competition audit rows exist; export them before rolling back 20261223100000';
        END IF;
    END IF;
END
$$;

DROP TABLE IF EXISTS competition_audit_events;
DROP FUNCTION IF EXISTS public.competition_audit_append_only();
