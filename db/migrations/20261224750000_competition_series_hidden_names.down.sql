-- Rolling back drops the marks. It refuses while a name is hidden in a Series,
-- which would show it again, or the lifecycle record says one was shown again.
SET LOCAL lock_timeout = '5s';

DO $$
BEGIN
    IF NOT EXISTS (
        SELECT 1 FROM information_schema.columns
        WHERE table_schema = 'public' AND table_name = 'competition_entrants' AND column_name = 'name_hidden_in_series'
    ) THEN
        RETURN;
    END IF;
    LOCK TABLE competition_entrants, competition_audit_events IN ACCESS EXCLUSIVE MODE;
    IF EXISTS (SELECT 1 FROM competition_entrants WHERE name_hidden_in_series)
        OR EXISTS (SELECT 1 FROM competition_audit_events WHERE kind = 'name_shown')
    THEN
        RAISE EXCEPTION 'names hidden in a series exist; rolling back 20261224750000 would show them';
    END IF;
    ALTER TABLE competition_entrants DROP COLUMN name_hidden_in_series;
    ALTER TABLE competition_audit_events DROP CONSTRAINT IF EXISTS competition_audit_events_kind_check;
    ALTER TABLE competition_audit_events
        ADD CONSTRAINT competition_audit_events_kind_check CHECK (kind IN (
            'created', 'updated', 'status', 'archived', 'restored', 'entrant_status',
            'published', 'staff_granted', 'staff_revoked', 'series_attached', 'series_detached',
            'name_hidden', 'copied_from', 'member_joined', 'member_left', 'entrant_renamed',
            'award_created', 'award_updated', 'award_deleted', 'award_archived', 'award_restored',
            'award_given', 'award_taken'));
END
$$;
