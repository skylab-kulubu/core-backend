-- The lifecycle record's kinds of an import, its revert and a download of the
-- leaderboard with e-mail addresses (docs/competitions.md "History"), beside
-- every kind so far. The numbers of the imports themselves are lower; the
-- list is widened here because the last migration that writes it decides.
--
-- 20261224760100 validates it.
SET LOCAL lock_timeout = '5s';

-- squawk-ignore ban-drop-constraint -- the wider kind check replaces it in the same transaction; every row there is holds it
ALTER TABLE competition_audit_events DROP CONSTRAINT IF EXISTS competition_audit_events_kind_check;
ALTER TABLE competition_audit_events
    ADD CONSTRAINT competition_audit_events_kind_check CHECK (kind IN (
        'created', 'updated', 'status', 'archived', 'restored', 'entrant_status',
        'published', 'staff_granted', 'staff_revoked', 'series_attached', 'series_detached',
        'name_hidden', 'name_shown', 'copied_from', 'member_joined', 'member_left', 'entrant_renamed',
        'award_created', 'award_updated', 'award_deleted', 'award_archived', 'award_restored',
        'award_given', 'award_taken', 'results_imported', 'import_reverted', 'emails_exported')) NOT VALID;
