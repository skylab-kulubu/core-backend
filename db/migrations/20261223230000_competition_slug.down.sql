-- Rolling back drops the public addresses. It refuses while a result is
-- published: its address may be out there, and coming back would make
-- another one.
SET LOCAL lock_timeout = '5s';

DO $$
BEGIN
    IF to_regclass('public.competition_results') IS NOT NULL
        AND EXISTS (SELECT 1 FROM competition_results)
    THEN
        RAISE EXCEPTION 'published competition results exist; rolling back 20261223230000 would lose their addresses';
    END IF;
END
$$;

DROP TRIGGER IF EXISTS competitions_set_slug ON competitions;
DROP FUNCTION IF EXISTS public.competitions_set_slug();
DROP FUNCTION IF EXISTS public.competition_new_slug(TEXT);
ALTER TABLE IF EXISTS competitions DROP COLUMN IF EXISTS slug;
