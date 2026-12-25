-- Rolling back drops the awards. It refuses while one exists, or the
-- lifecycle record or a published result names one: neither may lose it.
SET LOCAL lock_timeout = '5s';

DO $$
BEGIN
    IF to_regclass('public.competition_awards') IS NULL THEN
        RETURN;
    END IF;
    LOCK TABLE competition_awards, competition_result_rows, competition_audit_events IN ACCESS EXCLUSIVE MODE;
    IF EXISTS (SELECT 1 FROM competition_awards)
        OR EXISTS (SELECT 1 FROM competition_result_rows WHERE awards <> '[]'::jsonb)
        OR EXISTS (SELECT 1 FROM competition_audit_events WHERE kind LIKE 'award\_%')
    THEN
        RAISE EXCEPTION 'competition awards exist; rolling back 20261224200000 would lose them';
    END IF;
    ALTER TABLE competition_result_rows DROP COLUMN IF EXISTS awards;
    ALTER TABLE competition_audit_events DROP CONSTRAINT IF EXISTS competition_audit_events_kind_check;
    ALTER TABLE competition_audit_events
        ADD CONSTRAINT competition_audit_events_kind_check CHECK (kind IN (
            'created', 'updated', 'status', 'archived', 'restored', 'entrant_status',
            'published', 'staff_granted', 'staff_revoked', 'series_attached', 'series_detached',
            'name_hidden', 'copied_from', 'member_joined', 'member_left', 'entrant_renamed'));
END
$$;

DROP TABLE IF EXISTS competition_award_recipients;
DROP TABLE IF EXISTS competition_awards;
