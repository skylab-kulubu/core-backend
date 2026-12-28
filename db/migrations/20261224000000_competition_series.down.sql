-- Rolling back drops the Series. It refuses while one exists: nothing else
-- keeps its settings, its periods or which Competitions are in it.
SET LOCAL lock_timeout = '5s';

DO $$
BEGIN
    IF to_regclass('public.competition_series') IS NULL THEN
        RETURN;
    END IF;
    LOCK TABLE competition_series IN ACCESS EXCLUSIVE MODE;
    IF EXISTS (SELECT 1 FROM competition_series) THEN
        RAISE EXCEPTION 'competition series exist; rolling back 20261224000000 would lose their settings';
    END IF;
    ALTER TABLE competition_audit_events DROP COLUMN IF EXISTS series_id;
    ALTER TABLE competition_audit_events ALTER COLUMN competition_id SET NOT NULL;
    ALTER TABLE competitions DROP COLUMN IF EXISTS series_id;
END
$$;

DROP TABLE IF EXISTS competition_series_periods;
DROP TABLE IF EXISTS competition_series;
