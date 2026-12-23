-- Rolling back drops every assignment, and the release before reads none. It
-- refuses while one exists, taken back or not: who may run the Competition, and
-- who could, is said nowhere else by name.
SET LOCAL lock_timeout = '5s';

DO $$
BEGIN
    IF to_regclass('public.competition_staff') IS NULL THEN
        RETURN;
    END IF;
    LOCK TABLE competition_staff IN ACCESS EXCLUSIVE MODE;
    IF EXISTS (SELECT 1 FROM competition_staff) THEN
        RAISE EXCEPTION 'competition staff exist; rolling back 20261224500000 would lose them';
    END IF;
    DROP TABLE competition_staff;
END
$$;
