SET LOCAL lock_timeout = '5s';

DO $$
BEGIN
    IF to_regclass('public.problem_reports') IS NOT NULL THEN
        LOCK TABLE problem_reports IN ACCESS EXCLUSIVE MODE;
        IF EXISTS (SELECT 1 FROM problem_reports) THEN
            RAISE EXCEPTION 'refusing to drop problem_reports while it holds a report';
        END IF;
    END IF;
END
$$;

DROP TABLE IF EXISTS problem_reports;
